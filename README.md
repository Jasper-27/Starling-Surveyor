# 🦜 Starling-Surveyor

A Go CLI tool for summarizing Starling-style bank statement CSVs into readable markdown tables, with optional PDF chart output.

It is designed for quick month-by-month spending analysis, category breakdowns, and safe local use.

## Features

- Loads statement data from:
	- a single CSV file, or
	- all CSV files in a folder
- Defaults to reading all `*.csv` files in `statements/`
- De-duplicates transactions across files
- Supports date filtering with `--startDate` and `--endDate`
- Outputs markdown tables (optionally rendered in terminal)
- Generates a monthly spending PDF chart with `--graph-spending`

## Privacy & safety

- The repo is configured to ignore everything under `statements/` via [.gitignore](.gitignore), so statement files are not committed by default.
- Keep all sensitive CSVs inside `statements/`.

## Requirements

- Go installed (recommended: modern Go toolchain)
- Optional: [Glow](https://github.com/charmbracelet/glow) for rendered markdown in terminal
	- macOS: `brew install glow`

Install dependencies:

- `go mod tidy`

## CSV format expected

The script expects Starling export-style headers:

- `Date`
- `Counter Party`
- `Reference`
- `Type`
- `Amount (GBP)`
- `Balance (GBP)`
- `Spending Category`
- `Notes`

Transaction dates inside CSV files are parsed as `DD/MM/YYYY` (Starling format).

## Usage

Run from repo root:

- `go run summarize_csv.go`

### Options

- `--file <path>`: CSV file or folder containing CSV files (default: `statements/`)
- `--top <n>`: number of top categories/counterparties to show (default: `10`)
- `--startDate <date>`: inclusive start filter in `YYYY/MM/DD`
- `--endDate <date>`: inclusive end filter in `YYYY/MM/DD`
- `--graph-spending`: generate `monthly_spending_chart.pdf`
- `--render <bool>`: render markdown in terminal when possible (default: `true`)
- `--help`: show built-in help

## Examples

Analyze all CSVs in `statements/`:

- `go run summarize_csv.go`

Analyze a specific folder:

- `go run summarize_csv.go --file statements --top 15`

Analyze a single file:

- `go run summarize_csv.go --file statements/StarlingStatement_01-09-2025_28-02-2026.csv`

Filter by date range:

- `go run summarize_csv.go --startDate 2025/12/01 --endDate 2025/12/31`

Generate spending chart PDF:

- `go run summarize_csv.go --graph-spending`

Force raw markdown output (no terminal rendering):

- `go run summarize_csv.go --render=false`

## Output

The CLI prints markdown sections for:

- summary metrics (transactions, in/out/net, balances)
- transactions by type
- monthly net + monthly outgoing spend
- top spending categories (total + monthly average)
- top spending counterparties (total + monthly average)
- missing/blank column counts

If `--graph-spending` is enabled, it also saves:

- [monthly_spending_chart.pdf](monthly_spending_chart.pdf)

## Troubleshooting

- If dependencies are missing: `go mod tidy`
- If markdown isn’t rendered nicely, install Glow or run with `--render=false`
- If no files are found, confirm CSVs are in `statements/` or pass `--file`




