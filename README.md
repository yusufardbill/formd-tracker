# SEC Form D Funding Signals

Fresh US startup funding signals from **SEC Form D** filings. Every day, companies that raise money through private placements in the US file a Form D with the SEC. This Actor reads those filings from the official SEC EDGAR daily index and turns them into clean, filterable rows.

No API key, no login, no proxy needed.

## What you get

For each filing:

- Company name, CIK, entity type, state/country of incorporation, incorporation year
- City and state of the issuer
- Industry group (and a flag for pooled investment funds)
- Total offering amount, amount sold so far, amount remaining (USD)
- Date of first sale, number of investors already invested
- Security types (equity, debt, options, ...)
- Link to the filing on sec.gov

Optional: executive and director names with their roles (off by default, because names are personal data).

## Who it is for

- Sales and BD teams looking for recently funded companies to contact
- Investors and analysts tracking private fundraising activity
- Data teams that want a clean daily feed instead of parsing EDGAR themselves

## How it works

1. Reads the SEC daily index for each US business day in the window.
2. Fetches each Form D filing and extracts the structured data.
3. Applies your filters and writes the results to the dataset.

**Incremental mode** (on by default) remembers the last processed day in your Apify account, so a daily schedule only returns new filings and never duplicates.

Data covers the previous US business day (New York time), because the SEC publishes the daily index after the day ends.

## Input

| Field | Description |
|---|---|
| `incremental` | Continue from the last processed day (default: on) |
| `sinceDate` | Start date, `YYYY-MM-DD`. Windows are capped at 14 days per run |
| `maxItems` | Maximum results per run (default 100). Also works as a cost cap |
| `excludeFunds` | Skip pooled investment funds (default: on) |
| `includeAmendments` | Include Form D/A amendments (default: off) |
| `industryGroups` | Keep industries containing any of these words |
| `states` | Keep issuers in these US state codes |
| `minOfferingAmountUsd` | Minimum total offering size |
| `includeRelatedPersons` | Add names and roles of listed persons (default: off) |

## Example output

```json
{
  "accessionNumber": "0001234567-26-000001",
  "formType": "D",
  "filedDate": "2026-11-27",
  "cik": "0001234567",
  "companyName": "Acme Robotics, Inc.",
  "entityType": "Corporation",
  "jurisdictionOfIncorporation": "DELAWARE",
  "yearOfIncorporation": 2024,
  "city": "San Francisco",
  "state": "CA",
  "industryGroup": "Other Technology",
  "isPooledInvestmentFund": false,
  "dateOfFirstSale": "2026-11-20",
  "totalOfferingAmountUsd": 5000000,
  "totalAmountSoldUsd": 2000000,
  "totalRemainingUsd": 3000000,
  "investorsCount": 7,
  "securityTypes": ["equity"],
  "filingUrl": "https://www.sec.gov/Archives/edgar/data/1234567/0001234567-26-000001-index.html"
}
```

## Pricing

Pay per result. You are only charged for rows written to the dataset. Set a maximum cost per run in the run options, and the Actor stops at that limit.

## Good to know

- No results on weekends and US federal holidays: the SEC publishes no filings on those days.
- Offering amounts can be "indefinite" in the filing. Those appear as `null`.
- Data comes from public SEC EDGAR filings. This Actor is not affiliated with or endorsed by the SEC. It is not investment advice.
- If you use names of individuals, make sure your use complies with the privacy and marketing laws that apply to you.

## Feedback

Found a filing that parses wrong? Open an issue on the Actor page with the accession number and it will be fixed.
