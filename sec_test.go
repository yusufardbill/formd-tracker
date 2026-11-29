package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
