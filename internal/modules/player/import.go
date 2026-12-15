package player

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/media"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

const (
	maxImportRows   = 1000
	maxScannedRows  = 5000 // blank rows count here, so a huge empty sheet cannot spin
	importBatchSize = 500
	// Zip-bomb guards for excelize: total uncompressed size and per-XML-part size.
	unzipLimit    = 16 << 20
	unzipXMLLimit = 8 << 20
)

// RowError is one problem found in one spreadsheet row (1-based, as Excel shows it).
type RowError struct {
	Row     int    `json:"row"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ImportResult summarises an import or dry run.
type ImportResult struct {
	Valid    int        `json:"valid"`
	Invalid  int        `json:"invalid"`
	Inserted int        `json:"inserted"`
	Errors   []RowError `json:"errors"`
}

func tooManyRows() error {
	return apperr.New(http.StatusUnprocessableEntity, apperr.ImportInvalid, "Max 1000 players per file.")
}

func importInvalid(msg string) error {
	return apperr.New(http.StatusUnprocessableEntity, apperr.ImportInvalid, msg)
}

// column keys, by normalised header text.
var headerAliases = map[string]string{
	"name": "name", "player": "name", "playername": "name",
	"role":        "role",
	"country":     "country",
	"overseas":    "overseas",
	"basepricecr": "basePrice", "base": "basePrice", "baseprice": "basePrice",
	"set":          "set",
	"realteam":     "realTeam",
	"battingstyle": "battingStyle",
	"bowlingstyle": "bowlingStyle",
	"matches":      "matches",
	"runs":         "runs",
	"strikerate":   "strikeRate",
	"wickets":      "wickets",
	"cricbuzzname": "cricbuzzName",
	"photourl":     "photoUrl",
}

// normHeader lowercases and drops spaces and punctuation.
func normHeader(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type parsedRow struct {
	Row   int
	Input Input
	Name  string // trimmed
	Role  cricket.Role
}

// parseBasePrice reads "2", "1.5", "₹1.5 Cr", "1.5cr" or "50 L".
func parseBasePrice(raw string, def money.Cr) (money.Cr, string) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "₹")
	s = strings.TrimSpace(s)
	// The amount is read in the auction's unit; a unit word after it is just dropped.
	for _, suf := range []string{"crores", "crore", "cr", "lakhs", "lakh", "lacs", "lac", "thousands", "thousand", "l", "k"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
	}
	if s == "" {
		if strings.TrimSpace(raw) == "" {
			return def, ""
		}
		return 0, money.ErrFormat.Error()
	}
	if strings.HasPrefix(s, "-") {
		return 0, "must be more than zero"
	}
	v, err := money.ParseCr(s)
	if err != nil {
		return 0, money.ErrFormat.Error()
	}
	if v <= 0 {
		return 0, "must be more than zero"
	}
	return v, ""
}

func parseCount(raw string, max int) (int, string) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if s == "" {
		return 0, ""
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		// Sheets sometimes hand back "12.0".
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil || f != float64(int(f)) {
			return 0, "must be a whole number"
		}
		n = int(f)
	}
	if n < 0 || n > max {
		return 0, "must be between 0 and " + strconv.Itoa(max)
	}
	return n, ""
}

func parseStrikeRate(raw string) (float64, string) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if s == "" {
		return 0, ""
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, "must be a number"
	}
	if f < 0 || f > 1000 {
		return 0, "must be between 0 and 1000"
	}
	return f, ""
}

func parseBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "y", "yes", "true", "1":
		return true
	}
	return false
}

// textFields are the free-text columns checked by length in parseRow.
var textFields = []string{"country", "set", "realTeam", "battingStyle", "bowlingStyle", "cricbuzzName"}

// textLimits are the max lengths of textFields, read from the binding tags of
// createBody so the import and the create endpoint share one source. It panics
// at startup if a tag is malformed or a field has no positive limit.
var textLimits = func() map[string]int {
	out := map[string]int{}
	t := reflect.TypeOf(createBody{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		for _, rule := range strings.Split(f.Tag.Get("binding"), ",") {
			v, ok := strings.CutPrefix(rule, "max=")
			if !ok || f.Type.Kind() != reflect.String {
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				panic("player import: bad max= in binding tag of " + f.Name + ": " + rule)
			}
			out[key] = n
		}
	}
	for _, key := range textFields {
		if out[key] <= 0 {
			panic("player import: createBody has no positive max= limit for text field " + key)
		}
	}
	return out
}()

// templateBytes and localTemplateBytes are the static templates, built once.
var (
	templateBytes      = sync.OnceValues(func() ([]byte, error) { return buildTemplate(false) })
	localTemplateBytes = sync.OnceValues(func() ([]byte, error) { return buildTemplate(true) })
)

// iplOnlyColumns are template columns that only IPL auctions use.
var iplOnlyColumns = map[string]bool{"Country": true, "Overseas": true, "Real team": true, "Cricbuzz name": true}

// Template returns the downloadable sheet. The result is shared; do not modify it.
func Template() ([]byte, error) { return templateBytes() }

// LocalTemplate is the template for local auctions, without the IPL-only columns.
func LocalTemplate() ([]byte, error) { return localTemplateBytes() }

// parseSheet returns every non-blank data row (valid or not) plus the errors.
func parseSheet(r io.Reader, defaultBase money.Cr, mv *media.Validator) ([]parsedRow, []RowError, error) {
	f, err := excelize.OpenReader(r, excelize.Options{UnzipSizeLimit: unzipLimit, UnzipXMLSizeLimit: unzipXMLLimit})
	if err != nil {
		return nil, nil, importInvalid("That file could not be read as an .xlsx workbook.")
	}
	defer f.Close()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, nil, importInvalid("The workbook has no sheets.")
	}
	it, err := f.Rows(sheets[0])
	if err != nil {
		return nil, nil, importInvalid("The first sheet could not be read.")
	}
	defer it.Close()

	var (
		col     map[string]int // field key -> column index
		out     []parsedRow
		errs    []RowError
		seen    = map[string]bool{}
		rowNum  int
		scanned int
	)
	for it.Next() {
		rowNum++
		scanned++
		if scanned > maxScannedRows {
			return nil, nil, importInvalid("Sheet has too many rows; keep it under 1000 players.")
		}
		cells, err := it.Columns()
		if err != nil {
			return nil, nil, importInvalid("The first sheet could not be read.")
		}
		if isBlank(cells) {
			continue
		}
		if col == nil {
			col = map[string]int{}
			for i, h := range cells {
				if key, ok := headerAliases[normHeader(h)]; ok {
					if _, dup := col[key]; !dup {
						col[key] = i
					}
				}
			}
			var missing []string
			if _, ok := col["name"]; !ok {
				missing = append(missing, "Name")
			}
			if _, ok := col["role"]; !ok {
				missing = append(missing, "Role")
			}
			if len(missing) > 0 {
				return nil, nil, importInvalid("Missing required column: " + strings.Join(missing, ", ") + ".")
			}
			continue
		}
		if len(out) >= maxImportRows {
			return nil, nil, tooManyRows()
		}
		pr, rowErrs := parseRow(rowNum, cells, col, defaultBase, mv)
		// Names already seen earlier in the file (case-insensitive).
		if name := pr.Name; name != "" {
			key := strings.ToLower(name)
			if seen[key] {
				rowErrs = append(rowErrs, RowError{Row: rowNum, Field: "name", Message: "duplicate in file"})
			}
			seen[key] = true
		}
		out = append(out, pr)
		errs = append(errs, rowErrs...)
	}
	if err := it.Error(); err != nil {
		return nil, nil, importInvalid("The first sheet could not be read.")
	}
	if col == nil {
		return nil, nil, importInvalid("The file is empty.")
	}
	return out, errs, nil
}

func isBlank(cells []string) bool {
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func parseRow(row int, cells []string, col map[string]int, defaultBase money.Cr, mv *media.Validator) (parsedRow, []RowError) {
	get := func(key string) string {
		if i, ok := col[key]; ok && i < len(cells) {
			return strings.TrimSpace(cells[i])
		}
		return ""
	}
	var errs []RowError
	add := func(field, msg string) { errs = append(errs, RowError{Row: row, Field: field, Message: msg}) }

	in := Input{
		Name: get("name"), Role: get("role"), Country: get("country"), Overseas: parseBool(get("overseas")),
		Set: get("set"), RealTeam: get("realTeam"), BattingStyle: get("battingStyle"),
		BowlingStyle: get("bowlingStyle"), CricbuzzName: get("cricbuzzName"), PhotoURL: get("photoUrl"),
	}
	// Shared rules: name length, role, photo URL.
	name, role, fields := validateInput(in, mv)
	for _, k := range []string{"name", "role", "photoUrl"} {
		if msg, ok := fields[k]; ok {
			if k == "name" && in.Name == "" {
				msg = "is required"
			}
			if k == "role" && in.Role == "" {
				msg = "is required"
			}
			add(k, msg)
		}
	}
	for _, key := range textFields {
		if limit := textLimits[key]; utf8.RuneCountInString(get(key)) > limit {
			add(key, "must be at most "+strconv.Itoa(limit)+" characters")
		}
	}

	price, msg := parseBasePrice(get("basePrice"), defaultBase)
	if msg != "" {
		add("basePrice", msg)
	}
	in.BasePrice = &price

	var m string
	in.Stats.Matches, m = parseCount(get("matches"), 100000)
	if m != "" {
		add("stats.matches", m)
	}
	in.Stats.Runs, m = parseCount(get("runs"), 1000000)
	if m != "" {
		add("stats.runs", m)
	}
	in.Stats.Wickets, m = parseCount(get("wickets"), 100000)
	if m != "" {
		add("stats.wickets", m)
	}
	in.Stats.StrikeRate, m = parseStrikeRate(get("strikeRate"))
	if m != "" {
		add("stats.strikeRate", m)
	}
	return parsedRow{Row: row, Input: in, Name: name, Role: role}, errs
}

// Import validates an uploaded sheet and, unless dryRun or there are errors,
// inserts every row in one transaction with sequential numbers.
func (s *Service) Import(ctx context.Context, actorID, auctionID bson.ObjectID, r io.Reader, dryRun bool) (ImportResult, error) {
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return ImportResult{}, err
	}
	rows, errs, err := parseSheet(r, a.Rules.BasePrice, s.media)
	if err != nil {
		return ImportResult{}, err
	}
	if a.Kind == auction.KindLocal {
		// Local auctions have no overseas players or IPL fields; ignore those columns.
		for i := range rows {
			rows[i].Input.Overseas = false
			rows[i].Input.Country, rows[i].Input.RealTeam, rows[i].Input.CricbuzzName = "", "", ""
		}
	}
	if len(rows) == 0 {
		return ImportResult{}, importInvalid("The file has no player rows.")
	}

	// Names already in the auction.
	names := make([]string, 0, len(rows))
	for _, pr := range rows {
		if n := strings.ToLower(pr.Name); n != "" {
			names = append(names, n)
		}
	}
	existing, err := s.repo.existingNames(ctx, auctionID, names)
	if err != nil {
		return ImportResult{}, apperr.Internal(err)
	}
	for _, pr := range rows {
		if existing[strings.ToLower(pr.Name)] {
			errs = append(errs, RowError{Row: pr.Row, Field: "name", Message: "already exists"})
		}
	}
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Row < errs[j].Row })

	badRows := map[int]bool{}
	for _, e := range errs {
		badRows[e.Row] = true
	}
	res := ImportResult{Valid: len(rows) - len(badRows), Invalid: len(badRows), Errors: errs}
	if res.Errors == nil {
		res.Errors = []RowError{}
	}
	if dryRun || len(errs) > 0 {
		return res, nil
	}

	now := mongox.Now()
	players := make([]Player, 0, len(rows))
	for _, pr := range rows {
		in := pr.Input
		name, role := pr.Name, pr.Role
		players = append(players, Player{
			ID: bson.NewObjectID(), AuctionID: auctionID, Name: name, NameLower: strings.ToLower(name),
			Country: in.Country, Overseas: in.Overseas, Role: role,
			BattingStyle: in.BattingStyle, BowlingStyle: in.BowlingStyle, BasePrice: *in.BasePrice,
			Set: in.Set, RealTeam: in.RealTeam, Stats: in.Stats, PhotoURL: in.PhotoURL,
			CricbuzzName: in.CricbuzzName, Status: StatusUpcoming, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
	}

	if err := s.insertBatch(ctx, auctionID, players); err != nil {
		return ImportResult{}, err
	}
	res.Inserted = len(players)
	s.record(ctx, auctionID, actorID, activity.TypePlayersImported, bson.M{"count": len(players)})
	return res, nil
}

// insertBatch inserts players with the next free numbers in one transaction,
// retrying when a concurrent insert took a number.
func (s *Service) insertBatch(ctx context.Context, auctionID bson.ObjectID, players []Player) error {
	for attempt := 0; ; attempt++ {
		err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
			// Counts first: the auction document write lock serialises other inserts.
			if err := s.auctions.IncCounts(ctx, auctionID, map[string]int{"players": len(players)}); err != nil {
				return err
			}
			max, err := s.repo.maxNumber(ctx, auctionID)
			if err != nil {
				return err
			}
			for i := range players {
				players[i].Number = max + i + 1
			}
			for start := 0; start < len(players); start += importBatchSize {
				end := min(start+importBatchSize, len(players))
				if err := s.repo.insertMany(ctx, players[start:end]); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			return nil
		}
		if !mongox.IsDuplicateKey(err) || attempt+1 >= maxCreateTry {
			return apperr.As(err)
		}
	}
}

// buildTemplate builds the downloadable sheet: bold header, two example rows.
func buildTemplate(local bool) ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()
	const sheet = "Players"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	headers := []string{"Name", "Role", "Country", "Overseas", "Base price (Cr)", "Set", "Real team",
		"Batting style", "Bowling style", "Matches", "Runs", "Strike rate", "Wickets", "Cricbuzz name", "Photo URL"}
	examples := [][]any{
		{"Virat Kohli", "batter", "India", "No", 2, "Marquee", "RCB", "Right-hand bat", "Right-arm medium", 252, 8004, 131.97, 4, "Virat Kohli", ""},
		{"Jasprit Bumrah", "bowler", "India", "No", 1.5, "Set 1", "MI", "Right-hand bat", "Right-arm fast", 133, 56, 90.32, 165, "Jasprit Bumrah", ""},
	}
	widths := []float64{22, 12, 14, 10, 16, 12, 12, 18, 18, 10, 10, 12, 10, 20, 30}
	if local {
		var h2 []string
		var w2 []float64
		ex2 := make([][]any, len(examples))
		for i, h := range headers {
			if iplOnlyColumns[h] {
				continue
			}
			h2, w2 = append(h2, h), append(w2, widths[i])
			for r := range examples {
				ex2[r] = append(ex2[r], examples[r][i])
			}
		}
		headers, widths, examples = h2, w2, ex2
	}
	for i, h := range headers {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		if err := f.SetCellValue(sheet, cell, h); err != nil {
			return nil, err
		}
	}
	for r, row := range examples {
		for i, v := range row {
			cell, _ := excelize.CoordinatesToCellName(i+1, r+2)
			if err := f.SetCellValue(sheet, cell, v); err != nil {
				return nil, err
			}
		}
	}
	bold, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return nil, err
	}
	last, _ := excelize.CoordinatesToCellName(len(headers), 1)
	if err := f.SetCellStyle(sheet, "A1", last, bold); err != nil {
		return nil, err
	}
	for i, w := range widths {
		name, _ := excelize.ColumnNumberToName(i + 1)
		if err := f.SetColWidth(sheet, name, name, w); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
