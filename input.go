package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Input adalah bentuk mentah dari INPUT (sesuai .actor/input_schema.json).
type Input struct {
	SinceDate             string   `json:"sinceDate"`
	Incremental           *bool    `json:"incremental"`
	MaxItems              int      `json:"maxItems"`
	ExcludeFunds          *bool    `json:"excludeFunds"`
	IncludeAmendments     bool     `json:"includeAmendments"`
	IndustryGroups        []string `json:"industryGroups"`
	States                []string `json:"states"`
	MinOfferingAmountUsd  *int64   `json:"minOfferingAmountUsd"`
	ExcludeRealEstate     *bool    `json:"excludeRealEstate"`
	RequireAmountSold     *bool    `json:"requireAmountSold"`
	IncludeRelatedPersons *bool    `json:"includeRelatedPersons"`
}

// Config adalah Input yang sudah diberi default dan divalidasi.
type Config struct {
	SinceDate             time.Time // zero = tidak diisi
	Incremental           bool
	MaxItems              int
	ExcludeFunds          bool
	IncludeAmendments     bool
	IndustryGroups        []string // lowercase
	States                map[string]bool
	MinOfferingAmountUsd  int64
	ExcludeRealEstate     bool
	RequireAmountSold     bool
	IncludeRelatedPersons bool
}

const (
	defaultMaxItems = 100
	// Offering di bawah ini biasanya bukan pendanaan startup (mis. grant opsi karyawan).
	defaultMinOfferingUsd = 100000
	hardMaxItems          = 10000
)

func parseConfig(raw []byte) (Config, error) {
	var in Input
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return Config{}, fmt.Errorf("JSON rusak: %w", err)
		}
	}

	cfg := Config{
		Incremental:           true,
		ExcludeFunds:          true,
		IncludeAmendments:     in.IncludeAmendments,
		ExcludeRealEstate:     true,
		RequireAmountSold:     true,
		IncludeRelatedPersons: true,
		MinOfferingAmountUsd:  defaultMinOfferingUsd,
		MaxItems:              in.MaxItems,
	}
	if in.MinOfferingAmountUsd != nil {
		cfg.MinOfferingAmountUsd = *in.MinOfferingAmountUsd
	}
	if in.ExcludeRealEstate != nil {
		cfg.ExcludeRealEstate = *in.ExcludeRealEstate
	}
	if in.RequireAmountSold != nil {
		cfg.RequireAmountSold = *in.RequireAmountSold
	}
	if in.IncludeRelatedPersons != nil {
		cfg.IncludeRelatedPersons = *in.IncludeRelatedPersons
	}
	if in.Incremental != nil {
		cfg.Incremental = *in.Incremental
	}
	if in.ExcludeFunds != nil {
		cfg.ExcludeFunds = *in.ExcludeFunds
	}
	if cfg.MaxItems <= 0 {
		cfg.MaxItems = defaultMaxItems
	}
	if cfg.MaxItems > hardMaxItems {
		cfg.MaxItems = hardMaxItems
	}
	if cfg.MinOfferingAmountUsd < 0 {
		return Config{}, fmt.Errorf("minOfferingAmountUsd tidak boleh negatif")
	}

	if s := strings.TrimSpace(in.SinceDate); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return Config{}, fmt.Errorf("sinceDate harus berformat YYYY-MM-DD, dapat %q", s)
		}
		cfg.SinceDate = t
	}

	for _, g := range in.IndustryGroups {
		if g = strings.ToLower(strings.TrimSpace(g)); g != "" {
			cfg.IndustryGroups = append(cfg.IndustryGroups, g)
		}
	}
	if len(in.States) > 0 {
		cfg.States = map[string]bool{}
		for _, s := range in.States {
			if s = strings.ToUpper(strings.TrimSpace(s)); s != "" {
				cfg.States[s] = true
			}
		}
	}
	return cfg, nil
}

// isFund: dana pooled menurut industri ATAU menurut jenis sekuritas yang ditawarkan.
// Sebagian dana memilih industri lain (mis. "Other") tapi tetap mencentang pooled investment fund.
func isFund(r *Record) bool {
	if r.IsPooledInvestmentFund {
		return true
	}
	for _, s := range r.SecurityTypes {
		if s == "pooled-investment-fund" {
			return true
		}
	}
	return false
}

// match menerapkan filter input ke satu record.
func (c Config) match(r *Record) bool {
	if c.ExcludeFunds && isFund(r) {
		return false
	}
	if c.ExcludeRealEstate && isRealEstate(r.IndustryGroup) {
		return false
	}
	if len(c.IndustryGroups) > 0 {
		g := strings.ToLower(r.IndustryGroup)
		ok := false
		for _, want := range c.IndustryGroups {
			if strings.Contains(g, want) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	// Filter states dicocokkan ke kode mentah (mis. "CA", "A1") ATAU nama yang sudah
	// dinormalisasi (mis. "BRITISH COLUMBIA, CANADA"), keduanya case-insensitive.
	if c.States != nil && !c.States[strings.ToUpper(r.stateCode)] && !c.States[strings.ToUpper(r.State)] {
		return false
	}
	// Belum ada dana yang terjual sama sekali. nil (tidak diketahui) tidak dibuang.
	if c.RequireAmountSold && r.TotalAmountSoldUsd != nil && *r.TotalAmountSoldUsd == 0 {
		return false
	}
	// Jumlah tak diketahui (nil, mis. "Indefinite") tidak dibuang: tidak diketahui bukan berarti kecil.
	if c.MinOfferingAmountUsd > 0 && r.TotalOfferingAmountUsd != nil && *r.TotalOfferingAmountUsd < c.MinOfferingAmountUsd {
		return false
	}
	return true
}
