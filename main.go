package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // zona waktu America/New_York ikut di binary
)

const (
	maxWindowDays = 14 // batas rentang hari per run
	firstRunDays  = 1  // run pertama: kemarin dan sehari sebelumnya
	batchSize     = 25
	seenKeepDays  = 30
)

type deps struct {
	store Store
	sec   *SEC
	now   func() time.Time
	log   *log.Logger
}

func main() {
	logger := log.New(os.Stdout, "", log.LstdFlags|log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ua := strings.TrimSpace(os.Getenv("SEC_USER_AGENT"))
	if err := validateUserAgent(ua); err != nil {
		logger.Printf("ERROR: %v", err)
		os.Exit(1)
	}
	secBase := os.Getenv("SEC_BASE_URL") // hanya untuk pengujian lokal
	if secBase == "" {
		secBase = "https://www.sec.gov"
	}
	d := deps{
		store: newStoreFromEnv(logger),
		sec:   NewSEC(secBase, ua),
		now:   time.Now,
		log:   logger,
	}
	if err := run(ctx, d); err != nil {
		logger.Printf("ERROR: %v", err)
		os.Exit(1)
	}
}

// SEC mewajibkan User-Agent yang mengidentifikasi pemilik dan kontaknya.
func validateUserAgent(ua string) error {
	if ua == "" {
		return errors.New("env SEC_USER_AGENT kosong. Isi dengan format \"NamaAnda email@anda.com\" (wajib dari SEC)")
	}
	if !strings.Contains(ua, "@") || strings.Contains(ua, "example.") {
		return errors.New("SEC_USER_AGENT harus berisi email asli, bukan placeholder")
	}
	return nil
}

func run(ctx context.Context, d deps) error {
	raw, err := d.store.GetInput(ctx)
	if err != nil {
		return fmt.Errorf("baca input: %w", err)
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		return fmt.Errorf("input tidak valid: %w", err)
	}

	st := newState()
	stateOK := false
	if cfg.Incremental {
		if s, err := d.store.LoadState(ctx); err != nil {
			d.log.Printf("WARN state tidak bisa dibuka, jalan tanpa mode incremental: %v", err)
		} else {
			st, stateOK = s, true
		}
	}

	start, end, ok := computeWindow(cfg, st, d.now())
	if !ok {
		d.log.Println("Tidak ada hari baru untuk diproses. Selesai.")
		return nil
	}

	limit := cfg.MaxItems
	if rem, ok := d.store.Budget(ctx); ok && rem < limit {
		d.log.Printf("Batas biaya run membatasi hasil menjadi %d item", rem)
		limit = rem
	}
	if limit <= 0 {
		d.log.Println("Batas biaya run habis. Tidak ada item yang di-push.")
		return nil
	}
	d.log.Printf("Memproses %s s/d %s, maks %d item", start.Format("2006-01-02"), end.Format("2006-01-02"), limit)
	lastWorkday, hasWorkday := lastWorkdayIn(start, end)
	if !hasWorkday {
		d.log.Println("Tidak ada hari kerja baru di window ini (akhir pekan), tidak ada request ke SEC.")
	}

	var (
		pushed, attempted, failed  int
		skipped, skippedRealEstate int // tidak lolos filter input
		buf                        []any
		lastDone                   string
	)
	flush := func() error {
		err := d.store.PushItems(ctx, buf)
		if err == nil {
			buf = nil
		}
		return err
	}

days:
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		dayStr := day.Format("2006-01-02")
		// SEC tidak menerbitkan index di akhir pekan: selesai dan kosong, tanpa request.
		if isWeekend(day) {
			lastDone = dayStr
			continue
		}
		filings, missing, err := loadDay(ctx, d.sec, day)
		if err != nil {
			return fmt.Errorf("index %s: %w", dayStr, err)
		}
		if missing && day.Equal(lastWorkday) {
			d.log.Printf("Index %s belum terbit, dicoba lagi di run berikutnya", dayStr)
			break
		}
		if missing {
			d.log.Printf("%s: index tidak ada (hari libur?), dilewati", dayStr)
		}

		for _, f := range filings {
			if f.FormType == "D/A" && !cfg.IncludeAmendments {
				continue
			}
			if _, seen := st.Seen[f.Accession]; seen {
				continue
			}
			if pushed >= limit {
				if err := flush(); err != nil {
					return err
				}
				d.log.Printf("Batas %d item tercapai di tengah hari %s", limit, dayStr)
				break days // hari ini belum selesai, jangan majukan lastDone
			}

			attempted++
			body, code, err := d.sec.Get(ctx, f.FullTextPath())
			if errors.Is(err, errBlocked) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var rec *Record
			if err == nil && code == http.StatusOK {
				rec, err = parseFormD(body, f, cfg.IncludeRelatedPersons, d.now())
			} else if err == nil {
				err = fmt.Errorf("HTTP %d", code)
			}
			if err != nil {
				failed++
				d.log.Printf("WARN %s (%s): %v", f.Accession, f.Company, err)
				continue
			}

			st.Seen[f.Accession] = dayStr
			if !cfg.match(rec) {
				skipped++
				if cfg.ExcludeRealEstate && isRealEstate(rec.IndustryGroup) {
					skippedRealEstate++
				}
				continue
			}
			buf = append(buf, rec)
			pushed++
			if len(buf) >= batchSize {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if err := flush(); err != nil {
			return err
		}
		lastDone = dayStr
	}

	// Terlalu banyak yang gagal biasanya berarti skema SEC berubah. Jangan majukan state.
	if attempted >= 10 && failed*2 > attempted {
		return fmt.Errorf("%d dari %d filing gagal diparse, kemungkinan format SEC berubah", failed, attempted)
	}

	if cfg.Incremental && stateOK {
		if lastDone > st.LastDate {
			st.LastDate = lastDone
		}
		pruneSeen(st, d.now())
		if err := d.store.SaveState(ctx, st); err != nil {
			d.log.Printf("WARN gagal menyimpan state: %v", err)
		}
	}

	d.log.Printf("Selesai: %d item di-push, %d filing dicoba, %d gagal, %d tidak lolos filter (%d di antaranya real estate)",
		pushed, attempted, failed, skipped, skippedRealEstate)
	d.log.Printf("%d item di-push. Penagihan dilakukan otomatis oleh platform; angka final ada di detail run di Console (bisa telat beberapa detik).", pushed)
	return nil
}

// loadDay mengambil daftar Form D satu hari. missing=true bila index tidak ada.
// Pemanggil yang memutuskan: hari kerja terakhir window = belum terbit (jangan majukan
// state), hari kerja yang lebih lama = hari libur (selesai dan kosong).
func loadDay(ctx context.Context, sec *SEC, day time.Time) ([]Filing, bool, error) {
	body, code, err := sec.Get(ctx, dailyIndexPath(day))
	if err != nil {
		return nil, false, err
	}
	if code == http.StatusNotFound {
		return nil, true, nil
	}
	return parseFormIndex(body), false, nil
}

// Tanggal di window adalah tanggal kalender New York (lihat computeWindow),
// jadi Weekday() di sini sudah hari menurut New York.
func isWeekend(day time.Time) bool {
	wd := day.Weekday()
	return wd == time.Saturday || wd == time.Sunday
}

// lastWorkdayIn mencari hari kerja (Senin-Jumat) terakhir dalam [start, end].
func lastWorkdayIn(start, end time.Time) (time.Time, bool) {
	for d := end; !d.Before(start); d = d.AddDate(0, 0, -1) {
		if !isWeekend(d) {
			return d, true
		}
	}
	return time.Time{}, false
}

// computeWindow menentukan rentang hari (tanggal waktu New York, inklusif).
// end = kemarin, karena index hari ini belum lengkap.
func computeWindow(cfg Config, st *State, now time.Time) (start, end time.Time, ok bool) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		ny = time.UTC
	}
	n := now.In(ny)
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	end = today.AddDate(0, 0, -1)

	switch {
	case !cfg.SinceDate.IsZero():
		start = cfg.SinceDate
	case cfg.Incremental && st != nil && st.LastDate != "":
		last, err := time.Parse("2006-01-02", st.LastDate)
		if err != nil {
			start = end.AddDate(0, 0, -firstRunDays)
		} else {
			start = last.AddDate(0, 0, 1)
		}
	default:
		start = end.AddDate(0, 0, -firstRunDays)
	}

	if min := end.AddDate(0, 0, -(maxWindowDays - 1)); start.Before(min) {
		start = min
	}
	if start.After(end) {
		return start, end, false
	}
	return start, end, true
}

func pruneSeen(st *State, now time.Time) {
	cutoff := now.UTC().AddDate(0, 0, -seenKeepDays).Format("2006-01-02")
	for k, v := range st.Seen {
		if v < cutoff {
			delete(st.Seen, k)
		}
	}
}
