package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// errBlocked: SEC menolak (403). Jangan di-retry; biasanya User-Agent atau rate.
var errBlocked = errors.New("SEC menjawab 403: periksa SEC_USER_AGENT dan batas request")

// SEC adalah klien HTTP sederhana dengan rate limit dan retry.
// Aturan SEC: maks 10 request/detik dan wajib User-Agent yang jelas.
// Kita pakai 5 request/detik supaya aman.
type SEC struct {
	base     string
	ua       string
	hc       *http.Client
	interval time.Duration
	retries  int
	backoff  time.Duration

	mu   sync.Mutex
	last time.Time
}

func NewSEC(base, ua string) *SEC {
	return &SEC{
		base:     strings.TrimRight(base, "/"),
		ua:       ua,
		hc:       &http.Client{Timeout: 45 * time.Second},
		interval: 200 * time.Millisecond,
		retries:  3,
		backoff:  2 * time.Second,
	}
}

func (s *SEC) wait(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := time.Until(s.last.Add(s.interval)); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.last = time.Now()
	return nil
}

// File yang tidak ada di arsip SEC dijawab 403 dengan body XML gaya S3 (terverifikasi
// untuk daily index hari Sabtu), bukan 404. 403 lain (rate limit, User-Agent) = errBlocked.
const s3AccessDenied = "<Code>AccessDenied</Code>"

// Get mengembalikan body dan status. File tidak ada (404, atau 403 S3 AccessDenied)
// dikembalikan sebagai (nil, 404, nil).
func (s *SEC) Get(ctx context.Context, path string) ([]byte, int, error) {
	var lastErr error
	for attempt := 1; attempt <= s.retries; attempt++ {
		if err := s.wait(ctx); err != nil {
			return nil, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("User-Agent", s.ua)

		resp, err := s.hc.Do(req)
		if err == nil {
			limit := int64(25 << 20)
			if resp.StatusCode == http.StatusForbidden {
				limit = 4 << 10 // cukup untuk mengenali body S3
			}
			body, rerr := io.ReadAll(io.LimitReader(resp.Body, limit))
			resp.Body.Close()
			switch {
			case rerr != nil:
				lastErr = rerr
			case resp.StatusCode == http.StatusOK:
				return body, 200, nil
			case resp.StatusCode == http.StatusNotFound:
				return nil, 404, nil
			case resp.StatusCode == http.StatusForbidden && bytes.Contains(body, []byte(s3AccessDenied)):
				return nil, 404, nil
			case resp.StatusCode == http.StatusForbidden:
				return nil, 403, errBlocked
			case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
				lastErr = fmt.Errorf("SEC %s -> HTTP %d", path, resp.StatusCode)
			default:
				return nil, resp.StatusCode, fmt.Errorf("SEC %s -> HTTP %d", path, resp.StatusCode)
			}
		} else {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			lastErr = err
		}

		if attempt < s.retries {
			t := time.NewTimer(s.backoff * time.Duration(attempt))
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, 0, ctx.Err()
			}
		}
	}
	return nil, 0, fmt.Errorf("gagal setelah %d percobaan: %w", s.retries, lastErr)
}

// Filing adalah satu baris di daily index.
type Filing struct {
	FormType  string // D atau D/A
	Company   string
	CIK       string
	DateFiled string // YYYY-MM-DD
	Path      string // edgar/data/<cik>/<accession>.txt
	Accession string // 0001234567-26-000001
}

func (f Filing) FullTextPath() string { return "/Archives/" + f.Path }

// IndexURL adalah halaman indeks filing di sec.gov (pola dari dokumentasi SEC).
func (f Filing) IndexURL() string {
	return fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s-index.html", f.CIK, f.Accession)
}

func dailyIndexPath(day time.Time) string {
	q := (int(day.Month())-1)/3 + 1
	return fmt.Sprintf("/Archives/edgar/daily-index/%d/QTR%d/form.%s.idx", day.Year(), q, day.Format("20060102"))
}

var indexLine = regexp.MustCompile(`^(\S+)\s+(.+?)\s+(\d+)\s+(\d{4}-?\d{2}-?\d{2})\s+(edgar/data/\d+/(\d{10}-\d{2}-\d{6})\.txt)\s*$`)

// parseFormIndex membaca form.YYYYMMDD.idx dan hanya mengambil Form D dan D/A.
func parseFormIndex(body []byte) []Filing {
	var out []Filing
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		m := indexLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		if m[1] != "D" && m[1] != "D/A" {
			continue
		}
		date := m[4]
		if len(date) == 8 {
			date = date[:4] + "-" + date[4:6] + "-" + date[6:]
		}
		out = append(out, Filing{
			FormType:  m[1],
			Company:   strings.TrimSpace(m[2]),
			CIK:       m[3],
			DateFiled: date,
			Path:      m[5],
			Accession: m[6],
		})
	}
	return out
}
