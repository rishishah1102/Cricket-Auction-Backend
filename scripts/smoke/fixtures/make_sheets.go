//go:build ignore

// make_sheets writes the Excel fixtures used by scripts/smoke/import.sh (and the
// frontend tests) into this directory:  go run scripts/smoke/fixtures/make_sheets.go
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/xuri/excelize/v2"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
)

func main() {
	_, self, _, _ := runtime.Caller(0)
	dir := filepath.Dir(self)

	tpl, err := player.Template()
	check(err)
	check(os.WriteFile(filepath.Join(dir, "template.xlsx"), tpl, 0o644))

	// messy: odd header spellings, a blank row, thousands separators, a rupee price, role WK.
	write(dir, "messy.xlsx", [][]any{
		{"player name", "ROLE", "Base Price (Cr)", "Runs", "Overseas"},
		{"Messy Keeper", "WK", "₹1.5 Cr", "1,206", "Yes"},
		{},
		{"Messy Bowler", "Bowl", "1.5cr", "12", "no"},
		{"Messy Batter", "bat", 2, "3,400", "Y"},
		{"Default Price", "AR", "", "", ""},
	})

	// bad: row 3 duplicate name, row 4 bad price, row 5 bad role; row 2 is the only valid one.
	write(dir, "bad.xlsx", [][]any{
		{"Name", "Role", "Base price (Cr)"},
		{"Alpha One", "batter", 1},
		{"alpha one", "bowler", 1},
		{"Beta Two", "bowler", "abc"},
		{"Gamma Three", "spinner", 1},
	})

	// big: 1001 data rows.
	big := [][]any{{"Name", "Role"}}
	for i := 1; i <= 1001; i++ {
		big = append(big, []any{fmt.Sprintf("Big Player %04d", i), "batter"})
	}
	write(dir, "big.xlsx", big)

	check(os.WriteFile(filepath.Join(dir, "x.csv"), []byte("Name,Role\nCsv Player,batter\n"), 0o644))
}

func write(dir, name string, rows [][]any) {
	f := excelize.NewFile()
	defer f.Close()
	for r, row := range rows {
		for c, v := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+1)
			check(f.SetCellValue("Sheet1", cell, v))
		}
	}
	check(f.SaveAs(filepath.Join(dir, name)))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
