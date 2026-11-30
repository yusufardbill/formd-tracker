package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sampleIndex = `Description:           Daily Index of EDGAR Dissemination Feed by Form Type
Last Data Received:    Nov 27, 2026

Form Type   Company Name                                                  CIK         Date Filed  File Name
---------------------------------------------------------------------------------------------------------------------------
10-K        BIG COMPANY INC                                               111         2026-11-27  edgar/data/111/0000000111-26-000001.txt
D           Acme Robotics, Inc.                                           1234567     2026-11-27  edgar/data/1234567/0001234567-26-000001.txt
D/A         Old Startup Co                                                222         2026-11-27  edgar/data/222/0000000222-26-000002.txt
D           Big Capital Fund LP                                           7654321     2026-11-27  edgar/data/7654321/0007654321-26-000001.txt
DEF 14A     Proxy Corp                                                    333         2026-11-27  edgar/data/333/0000000333-26-000003.txt
`

func TestParseFormIndex(t *testing.T) {
	got := parseFormIndex([]byte(sampleIndex))
	if len(got) != 3 {
		t.Fatalf("mau 3 filing (D, D/A, D), dapat %d: %+v", len(got), got)
	}
	if got[0].Company != "Acme Robotics, Inc." || got[0].CIK != "1234567" || got[0].Accession != "0001234567-26-000001" {
		t.Errorf("baris 1 salah: %+v", got[0])
	}
	if got[1].FormType != "D/A" {
		t.Errorf("baris 2 harus D/A: %+v", got[1])
	}
	if got[0].FullTextPath() != "/Archives/edgar/data/1234567/0001234567-26-000001.txt" {
		t.Errorf("path salah: %s", got[0].FullTextPath())
	}
}

func TestDailyIndexPath(t *testing.T) {
	d := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	want := "/Archives/edgar/daily-index/2026/QTR4/form.20261127.idx"
	if got := dailyIndexPath(d); got != want {
		t.Errorf("got %s want %s", got, want)
	}
	if got := dailyIndexPath(time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)); got != "/Archives/edgar/daily-index/2026/QTR1/form.20260302.idx" {
		t.Errorf("QTR1 salah: %s", got)
	}
}

func fastSEC(url string) *SEC {
	s := NewSEC(url, "Test test@real.com")
	s.interval = 0
	s.backoff = time.Millisecond
	return s
}

func TestSECGet_UserAgentAndRetry(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "Test test@real.com" {
			t.Errorf("User-Agent salah: %q", r.Header.Get("User-Agent"))
		}
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	body, code, err := fastSEC(srv.URL).Get(context.Background(), "/x")
	if err != nil || code != 200 || string(body) != "ok" {
		t.Fatalf("body=%q code=%d err=%v", body, code, err)
	}
	if calls != 2 {
		t.Errorf("harus retry sekali, calls=%d", calls)
	}
}

func TestSECGet_404And403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	s := fastSEC(srv.URL)

	if _, code, err := s.Get(context.Background(), "/none"); err != nil || code != 404 {
		t.Errorf("404 harus (nil,404,nil): code=%d err=%v", code, err)
	}
	if _, _, err := s.Get(context.Background(), "/blocked"); !errors.Is(err, errBlocked) {
		t.Errorf("403 harus errBlocked, dapat %v", err)
	}
}

func TestSECRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	s := NewSEC(srv.URL, "T t@real.com")
	s.interval = 50 * time.Millisecond

	start := time.Now()
	for i := 0; i < 4; i++ {
		if _, _, err := s.Get(context.Background(), "/"); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 140*time.Millisecond {
		t.Errorf("4 request dengan interval 50ms harus >=150ms, hanya %v", el)
	}
}

const s3Body = `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>AccessDenied</Code><Message>Access Denied</Message><RequestId>R</RequestId><HostId>H</HostId></Error>`

// SEC asli menjawab file yang tidak ada dengan 403 + XML S3 (gzip). Harus jadi (nil, 404, nil), tanpa retry.
func TestSECGet_S3AccessDeniedIsNotFound(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(s3Body))
	zw.Close()
	for name, gzipped := range map[string]bool{"plain": false, "gzip": true} {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.Header().Set("Content-Type", "application/xml")
			if gzipped {
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusForbidden)
				w.Write(gz.Bytes())
				return
			}
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(s3Body))
		}))
		body, code, err := fastSEC(srv.URL).Get(context.Background(), "/Archives/edgar/daily-index/2026/QTR4/form.20261128.idx")
		srv.Close()
		if err != nil || code != 404 || body != nil {
			t.Errorf("%s: mau (nil, 404, nil), dapat (%q, %d, %v)", name, body, code, err)
		}
		if calls != 1 {
			t.Errorf("%s: tidak boleh retry, dapat %d request", name, calls)
		}
	}
}

// 403 lain tetap errBlocked, tanpa retry, dan pesannya mengarah ke User-Agent/batas request.
func TestSECGet_OtherForbiddenIsBlocked(t *testing.T) {
	cases := map[string]string{
		"html rate":   "<html><body>Request Rate Threshold Exceeded</body></html>",
		"html tool":   "<html><body>Your Request Originates from an Undeclared Automated Tool</body></html>",
		"kosong":      "",
		"S3 lain":     "<Error><Code>SignatureDoesNotMatch</Code></Error>",
		"lewat batas": strings.Repeat("x", 8<<10) + s3Body, // penanda di luar 4 KB pertama tidak dibaca
	}
	for name, b := range cases {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(b))
		}))
		_, code, err := fastSEC(srv.URL).Get(context.Background(), "/x")
		srv.Close()
		if !errors.Is(err, errBlocked) || code != 403 {
			t.Errorf("%s: mau errBlocked/403, dapat %d %v", name, code, err)
		}
		if calls != 1 {
			t.Errorf("%s: 403 tidak boleh di-retry, dapat %d request", name, calls)
		}
		if err != nil && !strings.Contains(err.Error(), "SEC_USER_AGENT") {
			t.Errorf("%s: pesan harus menyebut SEC_USER_AGENT: %v", name, err)
		}
	}
}
