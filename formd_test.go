package main

import (
	"strings"
	"testing"
	"time"
)

// Sampel sintetis berdasarkan skema Form D yang kami ketahui. BUKAN dari SEC langsung.
// Uji ke data asli lewat mode lokal (lihat DEPLOY_ID.md).
const sampleStartup = `<SEC-DOCUMENT>0001234567-26-000001.txt : 20261127
<SEC-HEADER>0001234567-26-000001.hdr.sgml : 20261127
</SEC-HEADER>
<DOCUMENT>
<TYPE>D
<XML>
<?xml version="1.0"?>
<edgarSubmission xmlns="http://www.sec.gov/edgar/formd">
  <schemaVersion>X0708</schemaVersion>
  <submissionType>D</submissionType>
  <primaryIssuer>
    <cik>0001234567</cik>
    <entityName>Acme Robotics, Inc.</entityName>
    <issuerAddress>
      <street1>1 Main St</street1>
      <city>San Francisco</city>
      <stateOrCountry>CA</stateOrCountry>
      <zipCode>94105</zipCode>
    </issuerAddress>
    <issuerPhoneNumber>555-0100</issuerPhoneNumber>
    <jurisdictionOfInc>DELAWARE</jurisdictionOfInc>
    <entityType>Corporation</entityType>
    <yearOfInc><value>2024</value></yearOfInc>
  </primaryIssuer>
  <relatedPersonsList>
    <relatedPersonInfo>
      <relatedPersonName><firstName>Jane</firstName><lastName>Doe</lastName></relatedPersonName>
      <relatedPersonRelationshipList>
        <relationship>Executive Officer</relationship>
        <relationship>Director</relationship>
      </relatedPersonRelationshipList>
    </relatedPersonInfo>
  </relatedPersonsList>
  <offeringData>
    <industryGroup><industryGroupType>Other Technology</industryGroupType></industryGroup>
    <typeOfFiling>
      <newOrAmendment><isAmendment>false</isAmendment></newOrAmendment>
      <dateOfFirstSale><value>2026-11-20</value></dateOfFirstSale>
    </typeOfFiling>
    <typesOfSecuritiesOffered><isEquityType>true</isEquityType><isDebtType>false</isDebtType></typesOfSecuritiesOffered>
    <offeringSalesAmounts>
      <totalOfferingAmount>5,000,000</totalOfferingAmount>
      <totalAmountSold>2000000</totalAmountSold>
      <totalRemaining>3000000</totalRemaining>
    </offeringSalesAmounts>
    <investors><totalNumberAlreadyInvested>7</totalNumberAlreadyInvested></investors>
  </offeringData>
</edgarSubmission>
</XML>
</DOCUMENT>
</SEC-DOCUMENT>`

func sampleFund() string {
	s := strings.Replace(sampleStartup, "Acme Robotics, Inc.", "Big Capital Fund LP", 1)
	s = strings.Replace(s, "Other Technology", "Pooled Investment Fund", 1)
	s = strings.Replace(s, "0001234567", "0007654321", -1)
	s = strings.Replace(s, "<totalOfferingAmount>5,000,000</totalOfferingAmount>", "<totalOfferingAmount>Indefinite</totalOfferingAmount>", 1)
	return s
}

var testNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func testFiling() Filing {
	return Filing{FormType: "D", CIK: "1234567", DateFiled: "2026-11-27", Accession: "0001234567-26-000001",
		Path: "edgar/data/1234567/0001234567-26-000001.txt"}
}

func TestParseFormD(t *testing.T) {
	rec, err := parseFormD([]byte(sampleStartup), testFiling(), true, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if rec.CompanyName != "Acme Robotics, Inc." || rec.State != "CA" || rec.City != "San Francisco" {
		t.Errorf("identitas salah: %+v", rec)
	}
	if rec.IndustryGroup != "Other Technology" || rec.IsPooledInvestmentFund {
		t.Errorf("industri salah: %q fund=%v", rec.IndustryGroup, rec.IsPooledInvestmentFund)
	}
	if rec.TotalOfferingAmountUsd == nil || *rec.TotalOfferingAmountUsd != 5000000 {
		t.Errorf("offering salah: %v", rec.TotalOfferingAmountUsd)
	}
	if rec.YearOfIncorporation == nil || *rec.YearOfIncorporation != 2024 {
		t.Errorf("tahun salah: %v", rec.YearOfIncorporation)
	}
	if rec.DateOfFirstSale == nil || *rec.DateOfFirstSale != "2026-11-20" {
		t.Errorf("first sale salah: %v", rec.DateOfFirstSale)
	}
	if rec.InvestorsCount == nil || *rec.InvestorsCount != 7 {
		t.Errorf("investor salah: %v", rec.InvestorsCount)
	}
	if len(rec.SecurityTypes) != 1 || rec.SecurityTypes[0] != "equity" {
		t.Errorf("securities salah: %v", rec.SecurityTypes)
	}
	if len(rec.RelatedPersons) != 1 || rec.RelatedPersons[0].Name != "Jane Doe" || len(rec.RelatedPersons[0].Relationships) != 2 {
		t.Errorf("related persons salah: %+v", rec.RelatedPersons)
	}
	if rec.FilingURL != "https://www.sec.gov/Archives/edgar/data/1234567/0001234567-26-000001-index.html" {
		t.Errorf("url salah: %s", rec.FilingURL)
	}
}

// sampleWith membuat varian sampleStartup dengan industri, jumlah offering, dan kode state lain.
func sampleWith(industry, amount, state string) string {
	s := strings.Replace(sampleStartup, "Other Technology", industry, 1)
	s = strings.Replace(s, "<totalOfferingAmount>5,000,000</totalOfferingAmount>", "<totalOfferingAmount>"+amount+"</totalOfferingAmount>", 1)
	return strings.Replace(s, "<stateOrCountry>CA</stateOrCountry>", "<stateOrCountry>"+state+"</stateOrCountry>", 1)
}

func TestNormalizeState(t *testing.T) {
	cases := map[string]string{
		"Z4":   "CANADA (Federal Level)",
		"A1":   "BRITISH COLUMBIA, CANADA",
		" y7 ": "GUERNSEY",
		"X0":   "UNITED KINGDOM",
		"CA":   "CA", // kode US dibiarkan
		"GA":   "GA", // Georgia (US), bukan negara Georgia (2Q)
		"PR":   "PR",
		"QQ":   "QQ", // tak dikenal: pass-through
		"":     "",
	}
	for in, want := range cases {
		if got := normalizeState(in); got != want {
			t.Errorf("normalizeState(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseFormD_NonUSState(t *testing.T) {
	rec, err := parseFormD([]byte(sampleWith("Other Technology", "5000000", "Z4")), testFiling(), false, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != "CANADA (Federal Level)" || rec.stateCode != "Z4" {
		t.Errorf("state = %q, code = %q", rec.State, rec.stateCode)
	}
}

func TestIsRealEstate(t *testing.T) {
	cases := map[string]bool{
		"Commercial": true, "Construction": true, "REITS and Finance": true, "REITS & Finance": true,
		"Residential": true, "Other Real Estate": true, " other real estate ": true,
		"Commercial Banking": false, "Other Technology": false, "Pooled Investment Fund": false, "": false,
	}
	for in, want := range cases {
		if got := isRealEstate(in); got != want {
			t.Errorf("isRealEstate(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseFormD_PersonsOptional(t *testing.T) {
	rec, err := parseFormD([]byte(sampleStartup), testFiling(), false, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.RelatedPersons) != 0 {
		t.Errorf("nama orang tidak boleh ikut kalau tidak diminta: %+v", rec.RelatedPersons)
	}
}

func TestParseFormD_FundIndefinite(t *testing.T) {
	rec, err := parseFormD([]byte(sampleFund()), testFiling(), false, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.IsPooledInvestmentFund {
		t.Error("harus terdeteksi sebagai fund")
	}
	if rec.TotalOfferingAmountUsd != nil {
		t.Errorf("Indefinite harus menjadi null, dapat %v", *rec.TotalOfferingAmountUsd)
	}
}

func TestParseFormD_Errors(t *testing.T) {
	if _, err := parseFormD([]byte("bukan filing"), testFiling(), false, testNow); err == nil {
		t.Error("harus error bila XML tidak ada")
	}
	empty := strings.Replace(sampleStartup, "Acme Robotics, Inc.", "", 1)
	if _, err := parseFormD([]byte(empty), testFiling(), false, testNow); err == nil {
		t.Error("harus error bila entityName kosong (deteksi skema berubah)")
	}
}

func TestParseAmount(t *testing.T) {
	cases := map[string]*int64{"5,000,000": ptr(5000000), "$1500": ptr(1500), "": nil, "Indefinite": nil, "-5": nil}
	for in, want := range cases {
		got := parseAmount(in)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("parseAmount(%q) = %v, want %v", in, got, want)
		}
	}
}

func ptr(v int64) *int64 { return &v }
