# SEC Form D Funding Signals

Fresh US startup funding signals from **SEC Form D** filings. Every day, companies that raise money through private placements in the US file a Form D with the SEC. This Actor reads those filings from the official SEC EDGAR daily index and turns them into clean, filterable rows.

No API key, no login, no proxy needed.

## What you get

For each filing:

- Company name, CIK, entity type, state/country of incorporation, incorporation year
- City and state of the issuer (non-US locations are shown as readable names, e.g. `BRITISH COLUMBIA, CANADA`, using the official EDGAR code list)
- Industry group (and a flag for pooled investment funds)
- Total offering amount, amount sold so far, amount remaining (USD)
- Date of first sale, number of investors already invested
- Security types (equity, debt, options, ...)
- Link to the filing on sec.gov

Executive, director and promoter names with their roles (on by default, can be turned off). Only names and roles are collected, no addresses or phone numbers.

## Who it is for

- Sales and BD teams looking for recently funded companies to contact
- Investors and analysts tracking private fundraising activity
- Data teams that want a clean daily feed instead of parsing EDGAR themselves

## How it works

1. Reads the SEC daily index for each US business day in the window.
2. Fetches each Form D filing and extracts the structured data.
3. Applies your filters and writes the results to the dataset.

**Noise filters are on by default.** Many Form D filings are not startup fundraises: real estate vehicles and tiny offerings such as employee option grants. By default the Actor skips pooled investment funds, real estate offerings, offerings below $100,000, and offerings that report $0 sold so far. Turn `excludeFunds`, `excludeRealEstate` and `requireAmountSold` off and set `minOfferingAmountUsd` to 0 to get every filing.

**Incremental mode** (on by default) remembers the last processed day in your Apify account, so a daily schedule only returns new filings and never duplicates.

Data covers the previous US business day (New York time), because the SEC publishes the daily index after the day ends.

## Input

| Field | Description |
|---|---|
| `incremental` | Continue from the last processed day (default: on) |
| `sinceDate` | Start date, `YYYY-MM-DD`. Windows are capped at 14 days per run |
| `maxItems` | Maximum results per run (default 100). Also works as a cost cap |
| `excludeFunds` | Skip pooled investment funds: industry "Pooled Investment Fund" or a security type of `pooled-investment-fund` (default: on) |
| `requireAmountSold` | Skip filings that report $0 sold so far. Unknown amounts are kept (default: on) |
| `includeAmendments` | Include Form D/A amendments (default: off) |
| `industryGroups` | Keep industries containing any of these words |
| `states` | Keep issuers in these state codes, e.g. `CA`. Non-US issuers match the EDGAR code (`A1`) or the readable name (`BRITISH COLUMBIA, CANADA`). Case-insensitive |
| `minOfferingAmountUsd` | Minimum total offering size in USD (default 100000). Filings with an indefinite amount are kept. 0 turns it off |
| `excludeRealEstate` | Skip real estate offerings: commercial, construction, REITs and finance, residential, other real estate (default: on). Banking is not affected |
| `includeRelatedPersons` | Add names and roles of listed persons (default: on) |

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
  "filingUrl": "https://www.sec.gov/Archives/edgar/data/1234567/0001234567-26-000001-index.html",
  "relatedPersons": [
    { "name": "Jane Doe", "relationships": ["Executive Officer", "Director"] }
  ]
}
```

For an issuer outside the US, `state` holds the readable name, for example `"state": "CANADA (Federal Level)"` or `"state": "BRITISH COLUMBIA, CANADA"`.

## Pricing

Pay per result: each row written to the dataset is one charged event (`apify-default-dataset-item`), so 25 results cost 25 events. Filings skipped by your filters are not charged. Set a maximum cost per run in the run options, and the Actor stops at that limit.

## Good to know

- No results on weekends and US federal holidays: the SEC publishes no filings on those days.
- Offering amounts can be "indefinite" in the filing. Those appear as `null`.
- Data comes from public SEC EDGAR filings. This Actor is not affiliated with or endorsed by the SEC. It is not investment advice.
- If you use names of individuals, make sure your use complies with the privacy and marketing laws that apply to you.

## Feedback

Found a filing that parses wrong? Open an issue on the Actor page with the accession number and it will be fixed.
