package main

import (
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jung-kurt/gofpdf"
)

const usageText = `Summarize Starling-style CSV statements as markdown tables.

This tool can:
- Read a single CSV file, or all CSV files in a folder
- Auto-read all *.csv files in the statements folder when --file is omitted
- De-duplicate transactions across all loaded files
- Filter transactions by date range
- Output raw markdown or terminal-rendered markdown

Usage:
	summarize_csv.go [options]

Options:
	--file <path>       CSV file or folder containing CSV files.
											Default: statements folder (*.csv)
	--top <n>           Number of top categories/counterparties to show.
											Default: 10
	--startDate <date>  Inclusive start date filter, format YYYY/MM/DD.
	--endDate <date>    Inclusive end date filter, format YYYY/MM/DD.
	--graph-spending    Generate a PDF chart of monthly spending (outgoing only).
											Output file: monthly_spending_chart.pdf
	--render <bool>     Render markdown in terminal when possible.
											Default: true
	--help              Show this help text.

Examples:
	go run summarize_csv.go
	go run summarize_csv.go --file statements --top 15
	go run summarize_csv.go --file statements --startDate 2025/10/01 --endDate 2025/12/31
	go run summarize_csv.go --graph-spending
	go run summarize_csv.go --render=false

Dependencies:
	Go toolchain must be installed.
	Optional terminal markdown renderer:
		brew install glow
	If dependencies are missing in a fresh folder, run:
		go mod tidy
`

type Transaction struct {
	Date         time.Time
	CounterParty string
	Reference    string
	Type         string
	AmountPence  int64
	BalancePence *int64
	Category     string
	Notes        string
}

const csvDateLayout = "02/01/2006"
const filterDateLayout = "2006/01/02"
const spendingChartFilename = "monthly_spending_chart.pdf"

func parsePence(raw string) (int64, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if s == "" {
		return 0, nil
	}

	sign := int64(1)
	if strings.HasPrefix(s, "-") {
		sign = -1
		s = strings.TrimPrefix(s, "-")
	} else if strings.HasPrefix(s, "+") {
		s = strings.TrimPrefix(s, "+")
	}

	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid money value: %q", raw)
	}

	wholePart := parts[0]
	if wholePart == "" {
		wholePart = "0"
	}
	whole, err := strconv.ParseInt(wholePart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid money value: %q", raw)
	}

	var frac int64
	if len(parts) == 2 {
		fracPart := parts[1]
		switch len(fracPart) {
		case 0:
			fracPart = "00"
		case 1:
			fracPart += "0"
		case 2:
			// good
		default:
			return 0, fmt.Errorf("money has too many decimal places: %q", raw)
		}
		frac, err = strconv.ParseInt(fracPart, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid money value: %q", raw)
		}
	}

	return sign * ((whole * 100) + frac), nil
}

func formatGBP(pence int64) string {
	sign := ""
	if pence < 0 {
		sign = "-"
		pence = -pence
	}
	whole := pence / 100
	frac := pence % 100
	return fmt.Sprintf("%s£%s.%02d", sign, withThousandsSep(whole), frac)
}

func withThousandsSep(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}

	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
		if len(s) > pre {
			b.WriteByte(',')
		}
	}

	for i := pre; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}

func detectCSVFiles(pathArg string) ([]string, error) {
	getCSVFilesInDir := func(dir string) ([]string, error) {
		matches, err := filepath.Glob(filepath.Join(dir, "*.csv"))
		if err != nil {
			return nil, err
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("no csv files found in directory: %s", dir)
		}
		for i := range matches {
			matches[i], err = filepath.Abs(matches[i])
			if err != nil {
				return nil, err
			}
		}
		sort.Strings(matches)
		return matches, nil
	}

	if strings.TrimSpace(pathArg) != "" {
		abs, err := filepath.Abs(pathArg)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("path not found: %s", abs)
			}
			return nil, err
		}

		if info.IsDir() {
			return getCSVFilesInDir(abs)
		}

		if strings.EqualFold(filepath.Ext(abs), ".csv") {
			return []string{abs}, nil
		}
		return nil, fmt.Errorf("file is not a csv: %s", abs)
	}

	return getCSVFilesInDir("statements")
}

func loadTransactionsFromFile(csvPath string) ([]Transaction, map[string]int, error) {
	f, err := os.Open(csvPath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.FieldsPerRecord = -1

	headers, err := r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, errors.New("csv appears to be empty")
		}
		return nil, nil, err
	}

	indexByHeader := make(map[string]int)
	for i, h := range headers {
		indexByHeader[strings.TrimSpace(h)] = i
	}

	required := []string{
		"Date",
		"Counter Party",
		"Reference",
		"Type",
		"Amount (GBP)",
		"Balance (GBP)",
		"Spending Category",
		"Notes",
	}
	for _, col := range required {
		if _, ok := indexByHeader[col]; !ok {
			return nil, nil, fmt.Errorf("csv is missing required column: %s", col)
		}
	}

	get := func(row []string, col string) string {
		idx := indexByHeader[col]
		if idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}

	missingCounts := make(map[string]int)
	var txs []Transaction

	for {
		row, err := r.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, nil, err
		}

		for _, col := range headers {
			v := get(row, strings.TrimSpace(col))
			if v == "" {
				missingCounts[strings.TrimSpace(col)]++
			}
		}

		date, err := time.Parse(csvDateLayout, get(row, "Date"))
		if err != nil {
			return nil, nil, fmt.Errorf("failed to parse date %q: %w", get(row, "Date"), err)
		}

		amount, err := parsePence(get(row, "Amount (GBP)"))
		if err != nil {
			return nil, nil, err
		}

		var balancePtr *int64
		balanceRaw := get(row, "Balance (GBP)")
		if balanceRaw != "" {
			bal, err := parsePence(balanceRaw)
			if err != nil {
				return nil, nil, err
			}
			balancePtr = &bal
		}

		category := get(row, "Spending Category")
		if category == "" {
			category = "UNCATEGORIZED"
		}

		txs = append(txs, Transaction{
			Date:         date,
			CounterParty: get(row, "Counter Party"),
			Reference:    get(row, "Reference"),
			Type:         get(row, "Type"),
			AmountPence:  amount,
			BalancePence: balancePtr,
			Category:     category,
			Notes:        get(row, "Notes"),
		})
	}

	return txs, missingCounts, nil
}

func transactionDedupKey(tx Transaction) string {
	balance := ""
	if tx.BalancePence != nil {
		balance = strconv.FormatInt(*tx.BalancePence, 10)
	}

	parts := []string{
		tx.Date.Format("2006-01-02"),
		tx.CounterParty,
		tx.Reference,
		tx.Type,
		strconv.FormatInt(tx.AmountPence, 10),
		balance,
		tx.Category,
		tx.Notes,
	}
	return strings.Join(parts, "\x1f")
}

func loadAndDeduplicateTransactions(csvPaths []string) ([]Transaction, map[string]int, int, error) {
	missingCounts := make(map[string]int)
	allTxs := make([]Transaction, 0)

	for _, csvPath := range csvPaths {
		txs, perFileMissing, err := loadTransactionsFromFile(csvPath)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%s: %w", csvPath, err)
		}

		allTxs = append(allTxs, txs...)
		for k, v := range perFileMissing {
			missingCounts[k] += v
		}
	}

	seen := make(map[string]struct{}, len(allTxs))
	unique := make([]Transaction, 0, len(allTxs))
	duplicatesRemoved := 0
	for _, tx := range allTxs {
		key := transactionDedupKey(tx)
		if _, exists := seen[key]; exists {
			duplicatesRemoved++
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, tx)
	}

	return unique, missingCounts, duplicatesRemoved, nil
}

func parseOptionalDate(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(filterDateLayout, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid date %q (expected YYYY/MM/DD)", raw)
	}
	return &t, nil
}

func filterTransactionsByDate(txs []Transaction, startDate, endDate *time.Time) []Transaction {
	if startDate == nil && endDate == nil {
		return txs
	}

	filtered := make([]Transaction, 0, len(txs))
	for _, tx := range txs {
		if startDate != nil && tx.Date.Before(*startDate) {
			continue
		}
		if endDate != nil && tx.Date.After(*endDate) {
			continue
		}
		filtered = append(filtered, tx)
	}
	return filtered
}

func printKeyValues(rows [][2]string) {
	maxLen := 0
	for _, kv := range rows {
		if len(kv[0]) > maxLen {
			maxLen = len(kv[0])
		}
	}
	for _, kv := range rows {
		fmt.Printf("%-*s : %s\n", maxLen, kv[0], kv[1])
	}
}

func escapeMarkdownCell(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}

func printMarkdownTable(w io.Writer, headers []string, rows [][]string) {
	fmt.Fprintf(w, "| %s |\n", strings.Join(headers, " | "))
	separators := make([]string, len(headers))
	for i := range headers {
		separators[i] = "---"
	}
	fmt.Fprintf(w, "| %s |\n", strings.Join(separators, " | "))
	for _, row := range rows {
		escaped := make([]string, len(row))
		for i, cell := range row {
			escaped[i] = escapeMarkdownCell(cell)
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(escaped, " | "))
	}
}

func renderMarkdownToTerminal(markdown string) error {
	glowPath, err := exec.LookPath("glow")
	if err != nil {
		return errors.New("markdown renderer not found: install 'glow' and rerun with --render=true, or use --render=false")
	}

	cmd := exec.Command(glowPath, "-s", "dark", "-")
	cmd.Stdin = strings.NewReader(markdown)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func generateMonthlySpendingChartPDF(months []string, monthlySpend map[string]int64, outputPath string) error {
	if len(months) == 0 {
		return errors.New("cannot generate spending chart: no monthly data")
	}

	pdf := gofpdf.New("L", "mm", "A4", "")
	pdf.SetMargins(10, 10, 10)
	pdf.AddPage()

	pdf.SetFont("Arial", "B", 16)
	pdf.CellFormat(0, 10, "Monthly Spending (Outgoing Only)", "", 1, "C", false, 0, "")
	pdf.SetFont("Arial", "", 10)
	pdf.CellFormat(0, 6, "Amounts in GBP", "", 1, "C", false, 0, "")

	chartX := 18.0
	chartY := 28.0
	chartW := 255.0
	chartH := 130.0

	maxSpend := 0.0
	for _, month := range months {
		v := float64(monthlySpend[month]) / 100.0
		if v > maxSpend {
			maxSpend = v
		}
	}
	if maxSpend <= 0 {
		maxSpend = 1
	}

	// Axes
	pdf.SetDrawColor(60, 60, 60)
	pdf.Line(chartX, chartY, chartX, chartY+chartH)
	pdf.Line(chartX, chartY+chartH, chartX+chartW, chartY+chartH)

	// Y-axis ticks and labels
	pdf.SetFont("Arial", "", 8)
	for i := 0; i <= 5; i++ {
		y := chartY + chartH - (float64(i)/5.0)*chartH
		value := (float64(i) / 5.0) * maxSpend
		pdf.SetDrawColor(220, 220, 220)
		pdf.Line(chartX, y, chartX+chartW, y)
		pdf.SetTextColor(80, 80, 80)
		pdf.Text(chartX-14, y+1.5, fmt.Sprintf("%.0f GBP", value))
	}

	count := float64(len(months))
	gap := 2.0
	barW := (chartW - gap*(count+1)) / count
	if barW < 3 {
		barW = 3
	}

	pdf.SetFillColor(51, 153, 255)
	pdf.SetTextColor(20, 20, 20)
	for i, month := range months {
		value := float64(monthlySpend[month]) / 100.0
		barH := (value / maxSpend) * chartH
		x := chartX + gap + float64(i)*(barW+gap)
		y := chartY + chartH - barH

		pdf.Rect(x, y, barW, barH, "F")

		// Month label
		pdf.SetFont("Arial", "", 7)
		pdf.TransformBegin()
		pdf.TransformRotate(45, x+barW/2, chartY+chartH+8)
		pdf.Text(x+barW/2-4, chartY+chartH+8, month)
		pdf.TransformEnd()
	}

	if err := pdf.OutputFileAndClose(outputPath); err != nil {
		return fmt.Errorf("failed to save chart pdf: %w", err)
	}

	return nil
}

func printRanked(title string, ranked []kvAmount, topN int) {
	fmt.Printf("\n%s\n", title)
	if len(ranked) == 0 {
		fmt.Println("  (none)")
		return
	}
	if topN > len(ranked) {
		topN = len(ranked)
	}
	for i := 0; i < topN; i++ {
		fmt.Printf("  %2d. %-30s %s\n", i+1, ranked[i].Key, formatGBP(ranked[i].Amount))
	}
}

type kvCount struct {
	Key   string
	Count int
}

type kvAmount struct {
	Key    string
	Amount int64
}

func summarize(csvPaths []string, topN int, startDate, endDate *time.Time, graph bool, w io.Writer) error {
	txs, missingCounts, duplicatesRemoved, err := loadAndDeduplicateTransactions(csvPaths)
	if err != nil {
		return err
	}
	txs = filterTransactionsByDate(txs, startDate, endDate)
	if len(txs) == 0 {
		fmt.Fprintln(w, "No transactions found for the selected date range.")
		return nil
	}

	txsByDate := make([]Transaction, len(txs))
	copy(txsByDate, txs)
	sort.Slice(txsByDate, func(i, j int) bool {
		return txsByDate[i].Date.Before(txsByDate[j].Date)
	})

	var inflow, outflow int64
	typeCounts := make(map[string]int)
	monthlyNet := make(map[string]int64)
	monthlySpend := make(map[string]int64)
	categorySpend := make(map[string]int64)
	counterPartySpend := make(map[string]int64)

	for _, tx := range txs {
		typeCounts[tx.Type]++
		monthlyNet[tx.Date.Format("2006-01")] += tx.AmountPence

		if tx.AmountPence > 0 {
			inflow += tx.AmountPence
		} else if tx.AmountPence < 0 {
			spent := -tx.AmountPence
			outflow += spent
			monthlySpend[tx.Date.Format("2006-01")] += spent
			categorySpend[tx.Category] += spent
			counterparty := tx.CounterParty
			if strings.TrimSpace(counterparty) == "" {
				counterparty = "UNKNOWN"
			}
			counterPartySpend[counterparty] += spent
		}
	}

	net := inflow - outflow

	dateRange := fmt.Sprintf("%s -> %s", txsByDate[0].Date.Format("02 Jan 2006"), txsByDate[len(txsByDate)-1].Date.Format("02 Jan 2006"))

	firstBalance := "N/A"
	if txs[0].BalancePence != nil {
		firstBalance = formatGBP(*txs[0].BalancePence)
	}
	lastBalance := "N/A"
	if txs[len(txs)-1].BalancePence != nil {
		lastBalance = formatGBP(*txs[len(txs)-1].BalancePence)
	}

	label := "multiple files"
	if len(csvPaths) == 1 {
		label = filepath.Base(csvPaths[0])
	}

	fmt.Fprintf(w, "\n## CSV Summary: %s\n\n", label)
	printMarkdownTable(
		w,
		[]string{"Metric", "Value"},
		[][]string{
			{"Source CSV files", strconv.Itoa(len(csvPaths))},
			{"Duplicate transactions removed", strconv.Itoa(duplicatesRemoved)},
			{"Date filter start", func() string {
				if startDate == nil {
					return "(none)"
				}
				return startDate.Format("02 Jan 2006")
			}()},
			{"Date filter end", func() string {
				if endDate == nil {
					return "(none)"
				}
				return endDate.Format("02 Jan 2006")
			}()},
			{"Transactions", strconv.Itoa(len(txs))},
			{"Date range", dateRange},
			{"Money in", formatGBP(inflow)},
			{"Money out", formatGBP(outflow)},
			{"Net", formatGBP(net)},
			{"First recorded balance", firstBalance},
			{"Last recorded balance", lastBalance},
		},
	)

	countsRanked := make([]kvCount, 0, len(typeCounts))
	for k, v := range typeCounts {
		countsRanked = append(countsRanked, kvCount{Key: k, Count: v})
	}
	sort.Slice(countsRanked, func(i, j int) bool {
		if countsRanked[i].Count == countsRanked[j].Count {
			return countsRanked[i].Key < countsRanked[j].Key
		}
		return countsRanked[i].Count > countsRanked[j].Count
	})

	fmt.Fprint(w, "\n## Transactions by type\n\n")
	typeRows := make([][]string, 0, len(countsRanked))
	for _, item := range countsRanked {
		typeRows = append(typeRows, []string{item.Key, strconv.Itoa(item.Count)})
	}
	printMarkdownTable(w, []string{"Type", "Count"}, typeRows)

	months := make([]string, 0, len(monthlyNet))
	for month := range monthlyNet {
		months = append(months, month)
	}
	sort.Strings(months)

	generatedChartPath := ""
	if graph {
		if err := generateMonthlySpendingChartPDF(months, monthlySpend, spendingChartFilename); err != nil {
			return err
		}
		absChartPath, err := filepath.Abs(spendingChartFilename)
		if err != nil {
			return err
		}
		generatedChartPath = absChartPath
	}

	fmt.Fprint(w, "\n## Monthly totals\n\n")
	monthlyRows := make([][]string, 0, len(months))
	for _, month := range months {
		monthlyRows = append(monthlyRows, []string{month, formatGBP(monthlyNet[month]), formatGBP(monthlySpend[month])})
	}
	printMarkdownTable(w, []string{"Month", "Net total", "Spent (outgoing only)"}, monthlyRows)

	monthCount := int64(len(months))
	if monthCount == 0 {
		monthCount = 1
	}

	rankedCategories := make([]kvAmount, 0, len(categorySpend))
	for k, v := range categorySpend {
		rankedCategories = append(rankedCategories, kvAmount{Key: k, Amount: v})
	}
	sort.Slice(rankedCategories, func(i, j int) bool {
		if rankedCategories[i].Amount == rankedCategories[j].Amount {
			return rankedCategories[i].Key < rankedCategories[j].Key
		}
		return rankedCategories[i].Amount > rankedCategories[j].Amount
	})

	rankedCounterParties := make([]kvAmount, 0, len(counterPartySpend))
	for k, v := range counterPartySpend {
		rankedCounterParties = append(rankedCounterParties, kvAmount{Key: k, Amount: v})
	}
	sort.Slice(rankedCounterParties, func(i, j int) bool {
		if rankedCounterParties[i].Amount == rankedCounterParties[j].Amount {
			return rankedCounterParties[i].Key < rankedCounterParties[j].Key
		}
		return rankedCounterParties[i].Amount > rankedCounterParties[j].Amount
	})

	fmt.Fprint(w, "\n## Top spending categories\n\n")
	if topN > len(rankedCategories) {
		topN = len(rankedCategories)
	}
	categoryRows := make([][]string, 0, topN)
	for i := 0; i < topN; i++ {
		total := rankedCategories[i].Amount
		avg := total / monthCount
		categoryRows = append(categoryRows, []string{rankedCategories[i].Key, formatGBP(total), formatGBP(avg)})
	}
	if len(categoryRows) == 0 {
		categoryRows = append(categoryRows, []string{"(none)", "£0.00", "£0.00"})
	}
	printMarkdownTable(w, []string{"Category", "Total", "Monthly average"}, categoryRows)

	fmt.Fprint(w, "\n## Top spending counterparties\n\n")
	counterpartyTopN := topN
	if counterpartyTopN > len(rankedCounterParties) {
		counterpartyTopN = len(rankedCounterParties)
	}
	counterpartyRows := make([][]string, 0, counterpartyTopN)
	for i := 0; i < counterpartyTopN; i++ {
		total := rankedCounterParties[i].Amount
		avg := total / monthCount
		counterpartyRows = append(counterpartyRows, []string{rankedCounterParties[i].Key, formatGBP(total), formatGBP(avg)})
	}
	if len(counterpartyRows) == 0 {
		counterpartyRows = append(counterpartyRows, []string{"(none)", "£0.00", "£0.00"})
	}
	printMarkdownTable(w, []string{"Counterparty", "Total", "Monthly average"}, counterpartyRows)

	fmt.Fprint(w, "\n## Missing/blank values by column\n\n")
	headers := make([]string, 0, len(missingCounts))
	for h := range missingCounts {
		headers = append(headers, h)
	}
	sort.Slice(headers, func(i, j int) bool {
		if missingCounts[headers[i]] == missingCounts[headers[j]] {
			return headers[i] < headers[j]
		}
		return missingCounts[headers[i]] > missingCounts[headers[j]]
	})
	shown := false
	missingRows := make([][]string, 0, len(headers))
	for _, h := range headers {
		if missingCounts[h] > 0 {
			missingRows = append(missingRows, []string{h, strconv.Itoa(missingCounts[h])})
			shown = true
		}
	}
	if !shown {
		missingRows = append(missingRows, []string{"(none)", "0"})
	}
	printMarkdownTable(w, []string{"Column", "Blank count"}, missingRows)

	if generatedChartPath != "" {
		fmt.Fprintf(w, "\nChart saved to: %s\n", generatedChartPath)
	}

	return nil
}

func main() {
	var filePath string
	var top int
	var render bool
	var startDateRaw string
	var endDateRaw string
	var graph bool

	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), usageText)
	}
	flag.StringVar(&filePath, "file", "", "Path to a CSV file or folder. If omitted, all *.csv files in the statements folder are used")
	flag.IntVar(&top, "top", 10, "How many top categories/counterparties to show")
	flag.StringVar(&startDateRaw, "startDate", "", "Inclusive start date filter (YYYY/MM/DD)")
	flag.StringVar(&endDateRaw, "endDate", "", "Inclusive end date filter (YYYY/MM/DD)")
	flag.BoolVar(&graph, "graph-spending", false, "Generate a month-by-month spending PDF chart")
	flag.BoolVar(&render, "render", true, "Render markdown for terminal display (set --render=false for raw markdown)")
	flag.Parse()

	if top <= 0 {
		fmt.Fprintln(os.Stderr, "Error: --top must be a positive integer")
		os.Exit(1)
	}

	startDate, err := parseOptionalDate(startDateRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	endDate, err := parseOptionalDate(endDateRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if startDate != nil && endDate != nil && endDate.Before(*startDate) {
		fmt.Fprintln(os.Stderr, "Error: --endDate cannot be earlier than --startDate")
		os.Exit(1)
	}

	csvPaths, err := detectCSVFiles(filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	if !render {
		if err := summarize(csvPaths, top, startDate, endDate, graph, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	var markdown strings.Builder
	if err := summarize(csvPaths, top, startDate, endDate, graph, &markdown); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	if err := renderMarkdownToTerminal(markdown.String()); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		fmt.Print(markdown.String())
	}
}
