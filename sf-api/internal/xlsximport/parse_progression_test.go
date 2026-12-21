package xlsximport

import (
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// TestRPEWeeklyStepFrom covers the remark that tells a block's effort to climb:
// the French "Ajouter 1 rpe/semaine" these sheets are written with, the English
// a coach might type instead, the spelled-out number, and the shorthand.
func TestRPEWeeklyStepFrom(t *testing.T) {
	cases := map[string]float64{
		"Ajouter 1 rpe/semaine":               1,
		"ajouter 1 rpe par semaine":           1,
		"AJOUTER 1 RPE/SEMAINE":               1, // case-insensitive
		"ajouter un rpe":                      1, // the amount spelled out
		"Ajouter un RPE":                      1,
		"augmenter d'1 rpe":                   1,
		"+1 RPE":                              1,
		"+2 rpe":                              2,
		"add 1 rpe/week":                      1,
		"increase 1 rpe per week":             1,
		"1 rpe/semaine":                       1, // a bare weekly rate, no verb
		"2 rpe par semaine":                   2,
		"0.5 rpe/week":                        0.5,
		"":                                    0,
		"keep it strict":                      0,
		"1- prendre un poids sous les talons": 0,
		"RPE cible 8":                         0, // a target, not a progression
	}
	for notes, want := range cases {
		if got := rpeWeeklyStepFrom(notes); got != want {
			t.Errorf("rpeWeeklyStepFrom(%q) = %g, want %g", notes, got, want)
		}
	}
}

// TestBlockRPEProgressionClimbs pins the defining behaviour: a block session is
// repeated every week, but a movement whose remark asks for it has its RPE
// raised one step per week, capped at 10, while a movement with no such remark
// stays flat.
func TestBlockRPEProgressionClimbs(t *testing.T) {
	// Index: 0=session A, 1=EXERCICES, 2=SÉRIES/REPS, 3=RPE, 4=ESTIMATIONS,
	// 5=REMARQUES, then four W columns each followed by RPE and COMMENTAIRE.
	rows := [][]string{
		{"", "EXERCICES", "SÉRIES/REPS", "RPE", "ESTIMATIONS", "REMARQUES",
			"W1", "RPE", "COMMENTAIRE", "W2", "RPE", "COMMENTAIRE",
			"W3", "RPE", "COMMENTAIRE", "W4", "RPE", "COMMENTAIRE"},
		{"SÉANCE 1", "SQUAT", "1 x 3", "6", "", "Ajouter 1 rpe/semaine"},
		{"", "BENCH", "1 x 1", "8", "", "+1 RPE"}, // climbs and must cap at 10
		{"", "CURL", "3 x 10", "8", "", "keep it strict"},
	}

	days, weeks := parseBlockSheet("TEST BLOCK", rows, 0, 0, &ParsedProgram{})
	if weeks != 4 {
		t.Fatalf("weeks = %d, want 4", weeks)
	}
	if len(days) != 4 {
		t.Fatalf("days = %d, want 4 (one session over four weeks)", len(days))
	}

	byWeek := map[int]ParsedDay{}
	for _, d := range days {
		byWeek[d.Week] = d
	}
	rpeOf := func(week, set int) float64 {
		s := byWeek[week].Sets[set]
		if s.RPE == nil {
			t.Fatalf("W%d set %d has no RPE", week, set)
		}
		return *s.RPE
	}

	// SQUAT (set 0): base 6, +1/week.
	for week, want := range map[int]float64{1: 6, 2: 7, 3: 8, 4: 9} {
		if got := rpeOf(week, 0); got != want {
			t.Errorf("SQUAT W%d RPE = %g, want %g", week, got, want)
		}
	}
	// BENCH (set 1): base 8, +1/week, capped at 10.
	for week, want := range map[int]float64{1: 8, 2: 9, 3: 10, 4: 10} {
		if got := rpeOf(week, 1); got != want {
			t.Errorf("BENCH W%d RPE = %g, want %g (capped at 10)", week, got, want)
		}
	}
	// CURL (sets 2-4): no progression remark, flat at 8 every week.
	for week := 1; week <= 4; week++ {
		if got := rpeOf(week, 2); got != 8 {
			t.Errorf("CURL W%d RPE = %g, want 8 (no progression)", week, got)
		}
	}

	// The base prescription must not have been mutated by the week that shares
	// its RPE pointer: week 1 keeps the authored value.
	if got := rpeOf(1, 0); got != 6 {
		t.Errorf("SQUAT W1 RPE = %g, want 6 - a later week mutated the base", got)
	}
}

// TestParseSkipsHiddenSheets covers the fix for the import that quietly pulled
// in a hidden sheet: a coach's workbook that still carried an old block under a
// hidden tab was turning a four-week upload into eight. Only visible sheets are
// imported, and a hidden one that holds a program is reported.
func TestParseSkipsHiddenSheets(t *testing.T) {
	f := excelize.NewFile()
	defer f.Close()

	header := []any{"", "EXERCICES", "SÉRIES/REPS", "RPE", "ESTIMATIONS", "REMARQUES", "W1", "RPE", "COMMENTAIRE"}
	writeBlock := func(sheet, movement string) {
		if err := f.SetSheetRow(sheet, "A1", &header); err != nil {
			t.Fatal(err)
		}
		if err := f.SetSheetRow(sheet, "A2", &[]any{"SÉANCE 1", movement, "1 x 3", "6"}); err != nil {
			t.Fatal(err)
		}
	}

	writeBlock("Sheet1", "VISIBLESQUAT")
	if _, err := f.NewSheet("OLD BLOCK"); err != nil {
		t.Fatal(err)
	}
	writeBlock("OLD BLOCK", "HIDDENSQUAT")
	if err := f.SetSheetVisible("OLD BLOCK", false); err != nil {
		t.Fatal(err)
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	program, err := Parse(buf.Bytes())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if program.Weeks != 1 {
		t.Errorf("weeks = %d, want 1 (only the visible one-week block)", program.Weeks)
	}
	for _, ex := range program.Exercises {
		if strings.EqualFold(ex.Slug, "hiddensquat") {
			t.Errorf("a movement from the hidden sheet was imported: %q", ex.Name)
		}
	}
	if !hasVisibleSquat(program) {
		t.Error("the visible sheet's movement was not imported")
	}

	// The skip is reported, naming the sheet, so a coach who hid a block by
	// accident can see why it is missing.
	reported := false
	for _, w := range program.Warnings {
		if strings.Contains(w, "OLD BLOCK") && strings.Contains(strings.ToLower(w), "hidden") {
			reported = true
		}
	}
	if !reported {
		t.Errorf("no warning named the skipped hidden sheet; warnings = %v", program.Warnings)
	}
}

func hasVisibleSquat(program *ParsedProgram) bool {
	for _, ex := range program.Exercises {
		if strings.EqualFold(ex.Slug, "visiblesquat") {
			return true
		}
	}
	return false
}
