package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Record adalah satu baris output di dataset.
type Record struct {
	AccessionNumber        string   `json:"accessionNumber"`
	FormType               string   `json:"formType"` // D atau D/A
	FiledDate              string   `json:"filedDate"`
	CIK                    string   `json:"cik"`
	CompanyName            string   `json:"companyName"`
	EntityType             string   `json:"entityType"`
	JurisdictionOfInc      string   `json:"jurisdictionOfIncorporation"`
	YearOfIncorporation    *int     `json:"yearOfIncorporation"`
	City                   string   `json:"city"`
	State                  string   `json:"state"`
	IndustryGroup          string   `json:"industryGroup"`
	IsPooledInvestmentFund bool     `json:"isPooledInvestmentFund"`
	DateOfFirstSale        *string  `json:"dateOfFirstSale"`
	TotalOfferingAmountUsd *int64   `json:"totalOfferingAmountUsd"`
	TotalAmountSoldUsd     *int64   `json:"totalAmountSoldUsd"`
	TotalRemainingUsd      *int64   `json:"totalRemainingUsd"`
	InvestorsCount         *int     `json:"investorsCount"`
	SecurityTypes          []string `json:"securityTypes"`
	FilingURL              string   `json:"filingUrl"`
	RelatedPersons         []Person `json:"relatedPersons,omitempty"`
	ScrapedAt              string   `json:"scrapedAt"`

	// Kode mentah stateOrCountry dari filing (mis. "Z4"). Tidak ikut output,
	// dipakai filter states supaya input kode tetap cocok setelah State dinormalisasi.
	stateCode string
}

type Person struct {
	Name          string   `json:"name"`
	Relationships []string `json:"relationships"`
}

// Struktur XML Form D (edgarSubmission). Field yang tidak dikenal diabaikan,
// jadi perubahan kecil skema tidak merusak parser.
type edgarSubmission struct {
	PrimaryIssuer struct {
		CIK           string `xml:"cik"`
		EntityName    string `xml:"entityName"`
		IssuerAddress struct {
			City           string `xml:"city"`
			StateOrCountry string `xml:"stateOrCountry"`
		} `xml:"issuerAddress"`
		JurisdictionOfInc string `xml:"jurisdictionOfInc"`
		EntityType        string `xml:"entityType"`
		YearOfInc         struct {
			Value string `xml:"value"`
		} `xml:"yearOfInc"`
	} `xml:"primaryIssuer"`
	RelatedPersonsList struct {
		Persons []struct {
			First         string   `xml:"relatedPersonName>firstName"`
			Middle        string   `xml:"relatedPersonName>middleName"`
			Last          string   `xml:"relatedPersonName>lastName"`
			Relationships []string `xml:"relatedPersonRelationshipList>relationship"`
		} `xml:"relatedPersonInfo"`
	} `xml:"relatedPersonsList"`
	OfferingData struct {
		IndustryGroup   string `xml:"industryGroup>industryGroupType"`
		IsAmendment     string `xml:"typeOfFiling>newOrAmendment>isAmendment"`
		DateOfFirstSale string `xml:"typeOfFiling>dateOfFirstSale>value"`
		Securities      struct {
			Equity       string `xml:"isEquityType"`
			Debt         string `xml:"isDebtType"`
			Option       string `xml:"isOptionToAcquireType"`
			OptionSecure string `xml:"isSecurityToBeAcquiredUponExerciseOfOptionToAcquireSecurityType"`
			Pooled       string `xml:"isPooledInvestmentFundType"`
			Tenant       string `xml:"isTenantInCommonType"`
			Mineral      string `xml:"isMineralPropertyType"`
			Other        string `xml:"isOtherType"`
		} `xml:"typesOfSecuritiesOffered"`
		TotalOffering  string `xml:"offeringSalesAmounts>totalOfferingAmount"`
		TotalSold      string `xml:"offeringSalesAmounts>totalAmountSold"`
		TotalRemaining string `xml:"offeringSalesAmounts>totalRemaining"`
		NumInvested    string `xml:"investors>totalNumberAlreadyInvested"`
	} `xml:"offeringData"`
}

var errNoXML = errors.New("blok <edgarSubmission> tidak ditemukan di filing")

// parseFormD mengekstrak XML dari full submission (.txt) lalu memetakannya ke Record.
func parseFormD(raw []byte, f Filing, includePersons bool, now time.Time) (*Record, error) {
	start := bytes.Index(raw, []byte("<edgarSubmission"))
	end := bytes.LastIndex(raw, []byte("</edgarSubmission>"))
	if start < 0 || end < 0 || end < start {
		return nil, errNoXML
	}
	end += len("</edgarSubmission>")

	var sub edgarSubmission
	if err := xml.Unmarshal(raw[start:end], &sub); err != nil {
		return nil, fmt.Errorf("XML tidak valid: %w", err)
	}
	pi := sub.PrimaryIssuer
	od := sub.OfferingData
	if strings.TrimSpace(pi.EntityName) == "" {
		return nil, errors.New("entityName kosong, kemungkinan skema berubah")
	}

	rec := &Record{
		AccessionNumber:        f.Accession,
		FormType:               f.FormType,
		FiledDate:              f.DateFiled,
		CIK:                    strings.TrimSpace(pi.CIK),
		CompanyName:            strings.TrimSpace(pi.EntityName),
		EntityType:             strings.TrimSpace(pi.EntityType),
		JurisdictionOfInc:      strings.TrimSpace(pi.JurisdictionOfInc),
		City:                   strings.TrimSpace(pi.IssuerAddress.City),
		State:                  normalizeState(pi.IssuerAddress.StateOrCountry),
		stateCode:              strings.TrimSpace(pi.IssuerAddress.StateOrCountry),
		IndustryGroup:          strings.TrimSpace(od.IndustryGroup),
		TotalOfferingAmountUsd: parseAmount(od.TotalOffering),
		TotalAmountSoldUsd:     parseAmount(od.TotalSold),
		TotalRemainingUsd:      parseAmount(od.TotalRemaining),
		SecurityTypes:          securityTypes(od.Securities),
		FilingURL:              f.IndexURL(),
		ScrapedAt:              now.UTC().Format(time.RFC3339),
	}
	if rec.CIK == "" {
		rec.CIK = f.CIK
	}
	rec.IsPooledInvestmentFund = strings.Contains(strings.ToLower(rec.IndustryGroup), "pooled investment fund")

	if y, err := strconv.Atoi(strings.TrimSpace(pi.YearOfInc.Value)); err == nil {
		rec.YearOfIncorporation = &y
	}
	if d := strings.TrimSpace(od.DateOfFirstSale); d != "" {
		rec.DateOfFirstSale = &d
	}
	if n, err := strconv.Atoi(strings.TrimSpace(od.NumInvested)); err == nil {
		rec.InvestorsCount = &n
	}

	// Hanya nama dan peran. Alamat/telepon orang sengaja tidak diambil.
	if includePersons {
		for _, p := range sub.RelatedPersonsList.Persons {
			name := strings.Join(strings.Fields(p.First+" "+p.Middle+" "+p.Last), " ")
			if name == "" {
				continue
			}
			rec.RelatedPersons = append(rec.RelatedPersons, Person{Name: name, Relationships: p.Relationships})
		}
	}
	return rec, nil
}

// normalizeState mengubah kode non-US EDGAR (mis. "Z4", "A1") menjadi nama terbaca
// sesuai daftar resmi SEC (statecodes.go). Kode US dan kode tak dikenal dikembalikan apa adanya.
func normalizeState(code string) string {
	code = strings.TrimSpace(code)
	if name, ok := edgarNonUSCodes[strings.ToUpper(code)]; ok {
		return name
	}
	return code
}

// XML Form D hanya menyimpan sub-tipe industri, bukan grup induknya (dicek di filing asli).
// Daftar sub-tipe grup "Real Estate" diambil dari Form D resmi (sec.gov/files/formd.pdf, Item 4).
// Dicocokkan persis, supaya "Commercial Banking" (grup Banking) tidak ikut.
var realEstateSubtypes = map[string]bool{
	"commercial":        true,
	"construction":      true,
	"reits and finance": true,
	"residential":       true,
	"other real estate": true,
}

func isRealEstate(industryGroup string) bool {
	g := strings.ToLower(strings.TrimSpace(industryGroup))
	return realEstateSubtypes[strings.ReplaceAll(g, "&", "and")]
}

// parseAmount mengubah "5,000,000" menjadi 5000000. "Indefinite" atau kosong -> nil.
func parseAmount(s string) *int64 {
	s = strings.NewReplacer(",", "", "$", "").Replace(strings.TrimSpace(s))
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return nil
	}
	v := int64(f)
	return &v
}

func securityTypes(s struct {
	Equity       string `xml:"isEquityType"`
	Debt         string `xml:"isDebtType"`
	Option       string `xml:"isOptionToAcquireType"`
	OptionSecure string `xml:"isSecurityToBeAcquiredUponExerciseOfOptionToAcquireSecurityType"`
	Pooled       string `xml:"isPooledInvestmentFundType"`
	Tenant       string `xml:"isTenantInCommonType"`
	Mineral      string `xml:"isMineralPropertyType"`
	Other        string `xml:"isOtherType"`
}) []string {
	out := []string{}
	add := func(v, label string) {
		if strings.EqualFold(strings.TrimSpace(v), "true") {
			out = append(out, label)
		}
	}
	add(s.Equity, "equity")
	add(s.Debt, "debt")
	add(s.Option, "option")
	add(s.OptionSecure, "security-on-option-exercise")
	add(s.Pooled, "pooled-investment-fund")
	add(s.Tenant, "tenant-in-common")
	add(s.Mineral, "mineral-property")
	add(s.Other, "other")
	return out
}
