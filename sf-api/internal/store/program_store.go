package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"strong-fish-api/internal/models"
)

type ProgramStore struct {
	pool *pgxpool.Pool
}

func NewProgramStore(pool *pgxpool.Pool) *ProgramStore {
	return &ProgramStore{pool: pool}
}

// programData is the JSONB payload of the programs table. The week count is
// deliberately absent: it's derived from the sessions (see programSelect), so a
// program built one session at a time can't drift out of step with a stored
// count.
type programData struct {
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	SourceFileName string `json:"sourceFileName,omitempty"`
	// Visibility is absent on every program written before sharing existed,
	// which is exactly why the zero value has to mean "club only" - see
	// models.NormalizeProgramVisibility.
	Visibility string `json:"visibility,omitempty"`
}

// dayData is the JSONB payload of the program_days table.
type dayData struct {
	Week     int    `json:"week"`
	Day      int    `json:"day"`
	Title    string `json:"title"`
	Position int    `json:"position"`
}

// setData is the JSONB payload of the program_sets table. No load is stored:
// see models.ProgramSet and package loadcalc.
type setData struct {
	Position     int      `json:"position"`
	Reps         int      `json:"reps"`
	RPE          *float64 `json:"rpe,omitempty"`
	Percentage   *float64 `json:"percentage,omitempty"`
	AbsoluteLoad *float64 `json:"absoluteLoad,omitempty"`
	LoadMode     string   `json:"loadMode"`
	Part         int      `json:"part,omitempty"`
	Notes        string   `json:"notes,omitempty"`
}

var programSelect = `
	SELECT p.id, coalesce(p.club_id::text, ''), p.author_id, p.data, p.created_at, p.updated_at,
	       ` + displayFullName("u") + `,
	       (SELECT count(*) FROM program_days WHERE program_id = p.id),
	       (SELECT count(*) FROM program_sets WHERE program_id = p.id),
	       (SELECT coalesce(max((data->>'week')::int), 0) FROM program_days WHERE program_id = p.id),
	       coalesce(c.data->>'name', '')
	FROM programs p
	JOIN users u ON u.id = p.author_id
	-- LEFT, because a program somebody wrote for themselves belongs to no
	-- club. An inner join here does not fail, it silently returns nothing -
	-- which is every personal program disappearing from every listing.
	LEFT JOIN clubs c ON c.id = p.club_id`

func scanProgram(row pgx.Row) (models.Program, error) {
	var p models.Program
	var raw []byte
	if err := row.Scan(&p.ID, &p.ClubID, &p.AuthorID, &raw, &p.CreatedAt, &p.UpdatedAt,
		&p.AuthorName, &p.DayCount, &p.SetCount, &p.Weeks, &p.ClubName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.Program{}, ErrNotFound
		}
		return models.Program{}, err
	}
	var d programData
	if err := json.Unmarshal(raw, &d); err != nil {
		return models.Program{}, err
	}
	p.Name = d.Name
	p.Description = d.Description
	p.SourceFileName = d.SourceFileName
	p.Visibility = models.NormalizeProgramVisibility(d.Visibility)
	return p, nil
}

func scanPrograms(rows pgx.Rows) ([]models.Program, error) {
	defer rows.Close()
	programs := []models.Program{}
	for rows.Next() {
		p, err := scanProgram(rows)
		if err != nil {
			return nil, err
		}
		programs = append(programs, p)
	}
	return programs, rows.Err()
}

// NewProgram is a whole parsed program, written in one transaction so a failed
// import never leaves a half-populated block behind.
type NewProgram struct {
	ClubID         string
	AuthorID       string
	Name           string
	Description    string
	SourceFileName string
	Visibility     string
	Days           []NewDay
}

type NewDay struct {
	Week     int
	Day      int
	Title    string
	Position int
	Sets     []NewSet
}

type NewSet struct {
	ExerciseID   string
	Position     int
	Reps         int
	RPE          *float64
	Percentage   *float64
	AbsoluteLoad *float64
	LoadMode     string
	Part         int
	Notes        string
}

// Create writes a program with all its days and sets.
func (s *ProgramStore) Create(ctx context.Context, p NewProgram) (models.Program, error) {
	data, err := json.Marshal(programData{
		Name: p.Name, Description: p.Description, SourceFileName: p.SourceFileName,
		Visibility: models.NormalizeProgramVisibility(p.Visibility),
	})
	if err != nil {
		return models.Program{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.Program{}, err
	}
	defer tx.Rollback(ctx)

	var programID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO programs (club_id, author_id, data) VALUES ($1::uuid, $2, $3) RETURNING id
	`, clubIDArg(p.ClubID), p.AuthorID, data).Scan(&programID); err != nil {
		return models.Program{}, err
	}

	for _, day := range p.Days {
		dayJSON, err := json.Marshal(dayData{Week: day.Week, Day: day.Day, Title: day.Title, Position: day.Position})
		if err != nil {
			return models.Program{}, err
		}

		var dayID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO program_days (program_id, data) VALUES ($1, $2) RETURNING id
		`, programID, dayJSON).Scan(&dayID); err != nil {
			return models.Program{}, err
		}

		for _, set := range day.Sets {
			setJSON, err := json.Marshal(setData{
				Position: set.Position, Reps: set.Reps, RPE: set.RPE, Percentage: set.Percentage,
				AbsoluteLoad: set.AbsoluteLoad, LoadMode: set.LoadMode, Part: set.Part, Notes: set.Notes,
			})
			if err != nil {
				return models.Program{}, err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO program_sets (program_id, day_id, exercise_id, data) VALUES ($1, $2, $3, $4)
			`, programID, dayID, set.ExerciseID, setJSON); err != nil {
				return models.Program{}, err
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return models.Program{}, err
	}
	return s.FindByID(ctx, programID)
}

// ReimportStats reports what re-importing a tweaked file changed, so a coach can
// confirm it refreshed the prescription - and see the one case where it had to
// discard saved data: a logged set the new file removed.
type ReimportStats struct {
	DaysAdded   int `json:"daysAdded"`
	DaysUpdated int `json:"daysUpdated"`
	DaysRemoved int `json:"daysRemoved"`
	SetsAdded   int `json:"setsAdded"`
	SetsUpdated int `json:"setsUpdated"`
	SetsRemoved int `json:"setsRemoved"`
	// LoggedSetsRemoved is how many of the removed sets an athlete had already
	// logged against - the only data a re-import discards, counted out loud
	// rather than lost silently.
	LoggedSetsRemoved int `json:"loggedSetsRemoved"`
}

// Reimport reconciles an existing program's sessions with a freshly parsed file,
// overwriting the prescription while keeping everything the athletes logged.
//
// The point is to let a coach re-upload a block they tweaked - new reps, a
// weekly RPE progression - without resetting the perceived RPE, comments and bar
// speed their athletes already saved. set_logs reference a program_set by id and
// session_feedback references a program_day by id (both ON DELETE CASCADE), so
// matched rows are updated in place and keep their ids; only rows the new file
// genuinely dropped are deleted.
//
// Days are matched by (week, day): a session the new file no longer has is
// removed, one it adds is inserted. Within a matched day, sets are matched by
// order - the nth prescribed set stays the nth, so the log saved against it
// stays with it - with extras removed and new ones appended. One transaction, so
// a failure leaves the program exactly as it was.
func (s *ProgramStore) Reimport(ctx context.Context, programID, sourceFileName string, days []NewDay) (ReimportStats, error) {
	var stats ReimportStats

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback(ctx)

	type dayKey struct{ week, day int }
	type existingDay struct {
		id        string
		week, day int
	}

	rows, err := tx.Query(ctx, `
		SELECT id, coalesce((data->>'week')::int, 0), coalesce((data->>'day')::int, 0)
		FROM program_days WHERE program_id = $1
		ORDER BY (data->>'week')::int, (data->>'day')::int, (data->>'position')::int
	`, programID)
	if err != nil {
		return stats, err
	}
	var allExisting []existingDay
	for rows.Next() {
		var ed existingDay
		if err := rows.Scan(&ed.id, &ed.week, &ed.day); err != nil {
			rows.Close()
			return stats, err
		}
		allExisting = append(allExisting, ed)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return stats, err
	}

	// A session is matched by (week, day). Several existing sessions can share a
	// key (a coach duplicated one); the first is the match target, and the rest
	// are left untouched rather than silently removed.
	matchTarget := map[dayKey]string{}
	for _, ed := range allExisting {
		k := dayKey{ed.week, ed.day}
		if _, seen := matchTarget[k]; !seen {
			matchTarget[k] = ed.id
		}
	}
	// The keys the new file carries, so a session it dropped can be told from
	// one it merely reordered.
	presentKeys := map[dayKey]bool{}
	for _, d := range days {
		presentKeys[dayKey{d.Week, d.Day}] = true
	}

	for _, day := range days {
		k := dayKey{day.Week, day.Day}
		dayJSON, err := json.Marshal(dayData{Week: day.Week, Day: day.Day, Title: day.Title, Position: day.Position})
		if err != nil {
			return stats, err
		}

		dayID, matched := matchTarget[k]
		if matched {
			if _, err := tx.Exec(ctx, `
				UPDATE program_days SET data = data || $2::jsonb, updated_at = now() WHERE id = $1
			`, dayID, dayJSON); err != nil {
				return stats, err
			}
			stats.DaysUpdated++
			// Consumed: a second new session with the same key would insert.
			delete(matchTarget, k)
		} else {
			if err := tx.QueryRow(ctx, `
				INSERT INTO program_days (program_id, data) VALUES ($1, $2) RETURNING id
			`, programID, dayJSON).Scan(&dayID); err != nil {
				return stats, err
			}
			stats.DaysAdded++
		}

		// Existing sets of this day, in prescription order, so the nth keeps the
		// log saved against the nth.
		var existingSetIDs []string
		if matched {
			ids, err := daySetIDs(ctx, tx, dayID)
			if err != nil {
				return stats, err
			}
			existingSetIDs = ids
		}

		for i, set := range day.Sets {
			setJSON, err := json.Marshal(setData{
				Position: set.Position, Reps: set.Reps, RPE: set.RPE, Percentage: set.Percentage,
				AbsoluteLoad: set.AbsoluteLoad, LoadMode: set.LoadMode, Part: set.Part, Notes: set.Notes,
			})
			if err != nil {
				return stats, err
			}
			if i < len(existingSetIDs) {
				if _, err := tx.Exec(ctx, `
					UPDATE program_sets SET exercise_id = $2, data = $3, updated_at = now() WHERE id = $1
				`, existingSetIDs[i], set.ExerciseID, setJSON); err != nil {
					return stats, err
				}
				stats.SetsUpdated++
			} else {
				if _, err := tx.Exec(ctx, `
					INSERT INTO program_sets (program_id, day_id, exercise_id, data) VALUES ($1, $2, $3, $4)
				`, programID, dayID, set.ExerciseID, setJSON); err != nil {
					return stats, err
				}
				stats.SetsAdded++
			}
		}

		// Sets the new file dropped from a session it kept.
		keep := len(day.Sets)
		if keep > len(existingSetIDs) {
			keep = len(existingSetIDs)
		}
		if extra := existingSetIDs[keep:]; len(extra) > 0 {
			logged, err := countLoggedSets(ctx, tx, extra)
			if err != nil {
				return stats, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM program_sets WHERE id = ANY($1::uuid[])`, extra); err != nil {
				return stats, err
			}
			stats.SetsRemoved += len(extra)
			stats.LoggedSetsRemoved += logged
		}
	}

	// Sessions the new file no longer has at all: removed, their sets, logs and
	// feedback going by cascade. A key still present but held by a duplicate
	// session is kept.
	for _, ed := range allExisting {
		if presentKeys[dayKey{ed.week, ed.day}] {
			continue
		}
		setIDs, err := daySetIDs(ctx, tx, ed.id)
		if err != nil {
			return stats, err
		}
		logged, err := countLoggedSets(ctx, tx, setIDs)
		if err != nil {
			return stats, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM program_days WHERE id = $1`, ed.id); err != nil {
			return stats, err
		}
		stats.DaysRemoved++
		stats.SetsRemoved += len(setIDs)
		stats.LoggedSetsRemoved += logged
	}

	if _, err := tx.Exec(ctx, `
		UPDATE programs SET data = data || jsonb_build_object('sourceFileName', $2::text), updated_at = now()
		WHERE id = $1
	`, programID, sourceFileName); err != nil {
		return stats, err
	}

	if err := tx.Commit(ctx); err != nil {
		return stats, err
	}
	return stats, nil
}

// daySetIDs lists a session's set ids, in prescription order.
func daySetIDs(ctx context.Context, tx pgx.Tx, dayID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM program_sets WHERE day_id = $1 ORDER BY (data->>'position')::int, created_at
	`, dayID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// countLoggedSets counts how many of the given sets an athlete has logged
// against, so a re-import that removes them can report the data it discards.
func countLoggedSets(ctx context.Context, tx pgx.Tx, setIDs []string) (int, error) {
	if len(setIDs) == 0 {
		return 0, nil
	}
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(DISTINCT set_id) FROM set_logs WHERE set_id = ANY($1::uuid[])
	`, setIDs).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *ProgramStore) FindByID(ctx context.Context, id string) (models.Program, error) {
	return scanProgram(s.pool.QueryRow(ctx, programSelect+` WHERE p.id = $1`, id))
}

// ListForClub returns a club's programs, newest first.
// FindPublicByID returns a program only when it has been shared publicly.
// The predicate lives in the query rather than in a caller-side check, so the
// unauthenticated path cannot read a private program even if it forgets to
// look at Visibility.
func (s *ProgramStore) FindPublicByID(ctx context.Context, id string) (models.Program, error) {
	return scanProgram(s.pool.QueryRow(ctx,
		programSelect+` WHERE p.id = $1 AND p.data->>'visibility' = $2`, id, models.ProgramVisibilityPublic))
}

func (s *ProgramStore) ListForClub(ctx context.Context, clubID string) ([]models.Program, error) {
	rows, err := s.pool.Query(ctx, programSelect+` WHERE p.club_id = $1 ORDER BY p.created_at DESC`, clubID)
	if err != nil {
		return nil, err
	}
	return scanPrograms(rows)
}

// UpdateMeta renames a program or changes its description; the sessions
// themselves are edited set by set.
// ListForAuthor returns the programs one member wrote for themselves - the
// ones with no club. A coach's club programs are listed by club, not here.
func (s *ProgramStore) ListForAuthor(ctx context.Context, authorID string) ([]models.Program, error) {
	rows, err := s.pool.Query(ctx,
		programSelect+` WHERE p.author_id = $1 AND p.club_id IS NULL ORDER BY p.created_at DESC`, authorID)
	if err != nil {
		return nil, err
	}
	return scanPrograms(rows)
}

// SetClub moves a program to another club, or - with a blank id - out of every
// club and into its author's own library.
func (s *ProgramStore) SetClub(ctx context.Context, id, clubID string) (models.Program, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE programs SET club_id = $2::uuid, updated_at = now() WHERE id = $1
	`, id, clubIDArg(clubID))
	if err != nil {
		return models.Program{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.Program{}, ErrNotFound
	}
	return s.FindByID(ctx, id)
}

func (s *ProgramStore) UpdateMeta(ctx context.Context, id, name, description, visibility string) (models.Program, error) {
	patch, err := json.Marshal(map[string]any{
		"name": name, "description": description,
		"visibility": models.NormalizeProgramVisibility(visibility),
	})
	if err != nil {
		return models.Program{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE programs SET data = data || $2::jsonb, updated_at = now() WHERE id = $1
	`, id, patch)
	if err != nil {
		return models.Program{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.Program{}, ErrNotFound
	}
	return s.FindByID(ctx, id)
}

func (s *ProgramStore) Delete(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM programs WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- days and sets ---

const daySelect = `SELECT id, program_id, data, created_at, updated_at FROM program_days`

func scanDay(row pgx.Row) (models.ProgramDay, error) {
	var d models.ProgramDay
	var raw []byte
	if err := row.Scan(&d.ID, &d.ProgramID, &raw, &d.CreatedAt, &d.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramDay{}, ErrNotFound
		}
		return models.ProgramDay{}, err
	}
	var payload dayData
	if err := json.Unmarshal(raw, &payload); err != nil {
		return models.ProgramDay{}, err
	}
	d.Week = payload.Week
	d.Day = payload.Day
	d.Title = payload.Title
	d.Position = payload.Position
	return d, nil
}

// ListDays returns a program's sessions in order.
func (s *ProgramStore) ListDays(ctx context.Context, programID string) ([]models.ProgramDay, error) {
	rows, err := s.pool.Query(ctx, daySelect+`
		WHERE program_id = $1
		ORDER BY (data->>'week')::int, (data->>'day')::int, (data->>'position')::int
	`, programID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	days := []models.ProgramDay{}
	for rows.Next() {
		d, err := scanDay(rows)
		if err != nil {
			return nil, err
		}
		days = append(days, d)
	}
	return days, rows.Err()
}

func (s *ProgramStore) FindDay(ctx context.Context, dayID string) (models.ProgramDay, error) {
	return scanDay(s.pool.QueryRow(ctx, daySelect+` WHERE id = $1`, dayID))
}

// AddDay appends a session to a program, for a coach building one by hand
// rather than importing it.
func (s *ProgramStore) AddDay(ctx context.Context, programID string, f NewDay) (models.ProgramDay, error) {
	data, err := json.Marshal(dayData{Week: f.Week, Day: f.Day, Title: f.Title, Position: f.Position})
	if err != nil {
		return models.ProgramDay{}, err
	}
	var dayID string
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO program_days (program_id, data) VALUES ($1, $2) RETURNING id
	`, programID, data).Scan(&dayID); err != nil {
		return models.ProgramDay{}, err
	}
	return s.FindDay(ctx, dayID)
}

// UpdateDay renumbers or renames a session.
func (s *ProgramStore) UpdateDay(ctx context.Context, dayID string, f NewDay) (models.ProgramDay, error) {
	patch, err := json.Marshal(dayData{Week: f.Week, Day: f.Day, Title: f.Title, Position: f.Position})
	if err != nil {
		return models.ProgramDay{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE program_days SET data = data || $2::jsonb, updated_at = now() WHERE id = $1
	`, dayID, patch)
	if err != nil {
		return models.ProgramDay{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.ProgramDay{}, ErrNotFound
	}
	return s.FindDay(ctx, dayID)
}

// DeleteDay removes a session; its sets go with it by cascade.
func (s *ProgramStore) DeleteDay(ctx context.Context, dayID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM program_days WHERE id = $1`, dayID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// NextDayNumber suggests where a new session goes: the next day of the last
// week, so repeatedly adding sessions fills a week before starting the next.
// Returns (1, 1) for an empty program.
func (s *ProgramStore) NextDayNumber(ctx context.Context, programID string) (week, day, position int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT coalesce(max((data->>'week')::int), 1),
		       coalesce(max((data->>'position')::int) + 1, 0)
		FROM program_days WHERE program_id = $1
	`, programID).Scan(&week, &position)
	if err != nil {
		return 0, 0, 0, err
	}

	err = s.pool.QueryRow(ctx, `
		SELECT coalesce(max((data->>'day')::int) + 1, 1)
		FROM program_days WHERE program_id = $1 AND (data->>'week')::int = $2
	`, programID, week).Scan(&day)
	if err != nil {
		return 0, 0, 0, err
	}
	return week, day, position, nil
}

// setSelect joins the exercise so a session renders without a lookup per row.
const setSelect = `
	SELECT ps.id, ps.program_id, ps.day_id, ps.exercise_id,
	       coalesce(e.data->>'slug', ''), coalesce(e.data->'labels', '{}'::jsonb),
	       coalesce((e.data->>'bodyweight')::boolean, false),
	       coalesce(e.data->>'oneRmRef', ''), coalesce(e.data->>'category', ''),
	       ps.data, ps.created_at, ps.updated_at
	FROM program_sets ps
	JOIN exercises e ON e.id = ps.exercise_id`

func scanSet(row pgx.Row) (models.ProgramSet, error) {
	var s models.ProgramSet
	var raw, labels []byte
	// category is selected for ordering/diagnostics but isn't part of a set.
	var category string
	if err := row.Scan(&s.ID, &s.ProgramID, &s.DayID, &s.ExerciseID,
		&s.ExerciseSlug, &labels, &s.Bodyweight, &s.ExerciseOneRMRef, &category,
		&raw, &s.CreatedAt, &s.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramSet{}, ErrNotFound
		}
		return models.ProgramSet{}, err
	}
	s.WithBelt = models.WithBelt(s.ExerciseOneRMRef, s.ExerciseSlug,
		s.ExerciseLabels["en"], s.ExerciseLabels["fr"])

	var d setData
	if err := json.Unmarshal(raw, &d); err != nil {
		return models.ProgramSet{}, err
	}
	if err := json.Unmarshal(labels, &s.ExerciseLabels); err != nil {
		return models.ProgramSet{}, err
	}
	s.Position = d.Position
	s.Reps = d.Reps
	s.RPE = d.RPE
	s.Percentage = d.Percentage
	s.AbsoluteLoad = d.AbsoluteLoad
	s.LoadMode = d.LoadMode
	s.Part = d.Part
	s.Notes = d.Notes
	return s, nil
}

func scanSets(rows pgx.Rows) ([]models.ProgramSet, error) {
	defer rows.Close()
	sets := []models.ProgramSet{}
	for rows.Next() {
		s, err := scanSet(rows)
		if err != nil {
			return nil, err
		}
		sets = append(sets, s)
	}
	return sets, rows.Err()
}

// ListSetsForProgram returns every set in a program, ordered by session then
// position.
func (s *ProgramStore) ListSetsForProgram(ctx context.Context, programID string) ([]models.ProgramSet, error) {
	rows, err := s.pool.Query(ctx, setSelect+`
		JOIN program_days pd ON pd.id = ps.day_id
		WHERE ps.program_id = $1
		ORDER BY (pd.data->>'week')::int, (pd.data->>'day')::int, (ps.data->>'position')::int
	`, programID)
	if err != nil {
		return nil, err
	}
	return scanSets(rows)
}

// ListSetsForDay returns one session's sets in order.
func (s *ProgramStore) ListSetsForDay(ctx context.Context, dayID string) ([]models.ProgramSet, error) {
	rows, err := s.pool.Query(ctx, setSelect+`
		WHERE ps.day_id = $1 ORDER BY (ps.data->>'position')::int
	`, dayID)
	if err != nil {
		return nil, err
	}
	return scanSets(rows)
}

func (s *ProgramStore) FindSet(ctx context.Context, setID string) (models.ProgramSet, error) {
	return scanSet(s.pool.QueryRow(ctx, setSelect+` WHERE ps.id = $1`, setID))
}

// UpdateSet edits one prescribed set - a coach adjusting a session after the
// import.
func (s *ProgramStore) UpdateSet(ctx context.Context, setID, exerciseID string, f NewSet) (models.ProgramSet, error) {
	patch, err := json.Marshal(setData{
		Position: f.Position, Reps: f.Reps, RPE: f.RPE, Percentage: f.Percentage,
		AbsoluteLoad: f.AbsoluteLoad, LoadMode: f.LoadMode, Part: f.Part, Notes: f.Notes,
	})
	if err != nil {
		return models.ProgramSet{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE program_sets SET exercise_id = $2, data = $3, updated_at = now() WHERE id = $1
	`, setID, exerciseID, patch)
	if err != nil {
		return models.ProgramSet{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.ProgramSet{}, ErrNotFound
	}
	return s.FindSet(ctx, setID)
}

// AddSet appends a set to a session.
func (s *ProgramStore) AddSet(ctx context.Context, programID, dayID, exerciseID string, f NewSet) (models.ProgramSet, error) {
	payload, err := json.Marshal(setData{
		Position: f.Position, Reps: f.Reps, RPE: f.RPE, Percentage: f.Percentage,
		AbsoluteLoad: f.AbsoluteLoad, LoadMode: f.LoadMode, Part: f.Part, Notes: f.Notes,
	})
	if err != nil {
		return models.ProgramSet{}, err
	}
	var setID string
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO program_sets (program_id, day_id, exercise_id, data)
		VALUES ($1, $2, $3, $4) RETURNING id
	`, programID, dayID, exerciseID, payload).Scan(&setID); err != nil {
		return models.ProgramSet{}, err
	}
	return s.FindSet(ctx, setID)
}

func (s *ProgramStore) DeleteSet(ctx context.Context, setID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM program_sets WHERE id = $1`, setID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// NextSetPosition returns the position to append a new set at in a session.
func (s *ProgramStore) NextSetPosition(ctx context.Context, dayID string) (int, error) {
	var next *int
	if err := s.pool.QueryRow(ctx, `
		SELECT max((data->>'position')::int) + 1 FROM program_sets WHERE day_id = $1
	`, dayID).Scan(&next); err != nil {
		return 0, err
	}
	if next == nil {
		return 0, nil
	}
	return *next, nil
}

// MoveDay puts a session at a chosen place in a week: the one it is already
// in, which reorders it, or another one, which moves it between weeks.
//
// Unlike a set, a session carries its place in its own name - the clients read
// "Week 1 - Day 2" off the week and day numbers - so reordering has to rewrite
// the day numbers, not a position nobody sees. Sessions are renumbered 1..n
// across the weeks touched, and any generated title follows its session to its
// new number.
func (s *ProgramStore) MoveDay(ctx context.Context, dayID string, week, index int) (models.ProgramDay, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.ProgramDay{}, err
	}
	defer tx.Rollback(ctx)

	var programID string
	var sourceWeek int
	if err := tx.QueryRow(ctx, `
		SELECT program_id::text, coalesce((data->>'week')::int, 1) FROM program_days WHERE id = $1
	`, dayID).Scan(&programID, &sourceWeek); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramDay{}, ErrNotFound
		}
		return models.ProgramDay{}, err
	}
	if week <= 0 {
		week = sourceWeek
	}

	if week != sourceWeek {
		if _, err := tx.Exec(ctx, `
			UPDATE program_days
			SET data = jsonb_set(data, '{week}', to_jsonb($2::int)), updated_at = now()
			WHERE id = $1
		`, dayID, week); err != nil {
			return models.ProgramDay{}, err
		}
		// The week it left is renumbered too, or it keeps a hole in its days.
		if err := renumberDays(ctx, tx, programID, sourceWeek, "", 0); err != nil {
			return models.ProgramDay{}, err
		}
	}
	if err := renumberDays(ctx, tx, programID, week, dayID, index); err != nil {
		return models.ProgramDay{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return models.ProgramDay{}, err
	}
	return s.FindDay(ctx, dayID)
}

// DuplicateDay copies a session and everything prescribed in it, keeping the
// day of the week it sits on.
//
// The copy goes in the program's last week when that day is free there, and
// into a week of its own after it when it is taken. That is how a block gets
// written: duplicate week 1's three sessions one after another and they land
// as week 2's day 1, day 2 and day 3 - each on the same day it had, none of
// them displacing anything.
//
// Nothing is renumbered. The copy takes the slot it was given, so a week with
// a gap in it keeps that gap rather than closing it under the coach.
//
// The copy keeps the original's title. A generated one is the exception, and
// has to be: it names the week and day it was made for, so carried over
// unchanged it would sit in a later week announcing itself as week 1.
func (s *ProgramStore) DuplicateDay(ctx context.Context, dayID string) (models.ProgramDay, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.ProgramDay{}, err
	}
	defer tx.Rollback(ctx)

	var programID, title string
	var day int
	if err := tx.QueryRow(ctx, `
		SELECT program_id::text, coalesce((data->>'day')::int, 1), coalesce(data->>'title', '')
		FROM program_days WHERE id = $1
	`, dayID).Scan(&programID, &day, &title); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramDay{}, ErrNotFound
		}
		return models.ProgramDay{}, err
	}

	var week int
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(max((data->>'week')::int), 1) FROM program_days WHERE program_id = $1
	`, programID).Scan(&week); err != nil {
		return models.ProgramDay{}, err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `
		SELECT exists(
			SELECT 1 FROM program_days
			WHERE program_id = $1
			  AND coalesce((data->>'week')::int, 1) = $2
			  AND coalesce((data->>'day')::int, 1) = $3)
	`, programID, week, day).Scan(&taken); err != nil {
		return models.ProgramDay{}, err
	}
	if taken {
		week++
	}
	if models.IsGeneratedDayTitle(title) {
		title = models.GeneratedDayTitle(week, day)
	}

	var newID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO program_days (program_id, data)
		SELECT program_id,
		       data || jsonb_build_object('week', $2::int, 'day', $3::int,
		                                  'position', $3::int, 'title', $4::text)
		FROM program_days WHERE id = $1
		RETURNING id::text
	`, dayID, week, day, title).Scan(&newID); err != nil {
		return models.ProgramDay{}, err
	}

	// A session is its sets. Copying the row alone would hand the coach an
	// empty day and call it a duplicate.
	if _, err := tx.Exec(ctx, `
		INSERT INTO program_sets (program_id, day_id, exercise_id, data)
		SELECT program_id, $2, exercise_id, data FROM program_sets WHERE day_id = $1
	`, dayID, newID); err != nil {
		return models.ProgramDay{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return models.ProgramDay{}, err
	}
	return s.FindDay(ctx, newID)
}

// renumberDays rewrites one week's day numbers as 1..n, in the order they
// already read in, optionally lifting moveID out and putting it back at index
// (1-based). Position is kept in step with the day number, and a generated
// title is regenerated so a session never advertises the number it used to
// have.
func renumberDays(ctx context.Context, tx pgx.Tx, programID string, week int, moveID string, index int) error {
	type dayRow struct {
		id    string
		title string
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, coalesce(data->>'title', '') FROM program_days
		WHERE program_id = $1 AND coalesce((data->>'week')::int, 1) = $2
		ORDER BY (data->>'day')::int, (data->>'position')::int, created_at
	`, programID, week)
	if err != nil {
		return err
	}
	days := []dayRow{}
	for rows.Next() {
		var d dayRow
		if err := rows.Scan(&d.id, &d.title); err != nil {
			rows.Close()
			return err
		}
		days = append(days, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	if moveID != "" {
		others := make([]dayRow, 0, len(days))
		var moved dayRow
		for _, d := range days {
			if d.id == moveID {
				moved = d
				continue
			}
			others = append(others, d)
		}
		if moved.id != "" {
			if index < 1 {
				index = 1
			}
			if index > len(others)+1 {
				index = len(others) + 1
			}
			days = append(append(others[:index-1:index-1], moved), others[index-1:]...)
		}
	}

	for i, d := range days {
		number := i + 1
		title := d.title
		if models.IsGeneratedDayTitle(title) {
			title = models.GeneratedDayTitle(week, number)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE program_days
			SET data = data || jsonb_build_object('day', $2::int, 'position', $2::int, 'title', $3::text),
			    updated_at = now()
			WHERE id = $1
		`, d.id, number, title); err != nil {
			return err
		}
	}
	return nil
}

// MoveSet puts a set at a chosen place in a session: the one it is already in,
// which reorders it, or another one, which moves it between days.
//
// Positions are rewritten 1..n over the whole session rather than nudged. An
// imported block numbers its sets from the spreadsheet's rows, so the stored
// positions arrive with gaps and ties, and "put this one third" has no single
// answer while two sets both claim position 3.
func (s *ProgramStore) MoveSet(ctx context.Context, setID, dayID string, position int) (models.ProgramSet, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.ProgramSet{}, err
	}
	defer tx.Rollback(ctx)

	var sourceDayID string
	if err := tx.QueryRow(ctx, `SELECT day_id::text FROM program_sets WHERE id = $1`, setID).Scan(&sourceDayID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramSet{}, ErrNotFound
		}
		return models.ProgramSet{}, err
	}

	if sourceDayID != dayID {
		if _, err := tx.Exec(ctx, `
			UPDATE program_sets SET day_id = $2, updated_at = now() WHERE id = $1
		`, setID, dayID); err != nil {
			return models.ProgramSet{}, err
		}
		// The session it left is renumbered too, or it keeps the hole.
		if err := renumberSets(ctx, tx, sourceDayID, "", 0); err != nil {
			return models.ProgramSet{}, err
		}
	}
	if err := renumberSets(ctx, tx, dayID, setID, position); err != nil {
		return models.ProgramSet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return models.ProgramSet{}, err
	}
	return s.FindSet(ctx, setID)
}

// DuplicateSet copies a set back into its own session, immediately after the
// original.
//
// The copy is made from the stored row, not from anything a client sends: a
// duplicate then keeps every field the original had, including any the editor
// does not show, and no field can be dropped on the way out and back.
func (s *ProgramStore) DuplicateSet(ctx context.Context, setID string) (models.ProgramSet, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return models.ProgramSet{}, err
	}
	defer tx.Rollback(ctx)

	var newID, dayID string
	// The copy carries the original's position, so ordering by position and
	// then by creation puts it directly behind the set it came from - which
	// is what the renumbering below then makes permanent.
	err = tx.QueryRow(ctx, `
		INSERT INTO program_sets (program_id, day_id, exercise_id, data)
		SELECT program_id, day_id, exercise_id, data FROM program_sets WHERE id = $1
		RETURNING id::text, day_id::text
	`, setID).Scan(&newID, &dayID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramSet{}, ErrNotFound
		}
		return models.ProgramSet{}, err
	}

	if err := renumberSets(ctx, tx, dayID, "", 0); err != nil {
		return models.ProgramSet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return models.ProgramSet{}, err
	}
	return s.FindSet(ctx, newID)
}

// renumberSets rewrites one session's positions as 1..n, in the order the
// sets already read in.
//
// When moveID is given, that set is lifted out of the order and put back at
// index (1-based), which is how a caller says "this one now sits here" without
// having to know what the other positions are. Ties are broken by creation
// time, so a set that was added later stays behind the one it was added after.
func renumberSets(ctx context.Context, tx pgx.Tx, dayID, moveID string, index int) error {
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM program_sets WHERE day_id = $1
		ORDER BY (data->>'position')::int, created_at
	`, dayID)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	if moveID != "" {
		others := make([]string, 0, len(ids))
		for _, id := range ids {
			if id != moveID {
				others = append(others, id)
			}
		}
		if index < 1 {
			index = 1
		}
		if index > len(others)+1 {
			index = len(others) + 1
		}
		ids = append(append(others[:index-1:index-1], moveID), others[index-1:]...)
	}

	for i, id := range ids {
		if _, err := tx.Exec(ctx, `
			UPDATE program_sets
			SET data = jsonb_set(data, '{position}', to_jsonb($2::int)), updated_at = now()
			WHERE id = $1
		`, id, i+1); err != nil {
			return err
		}
	}
	return nil
}

// --- assignments ---

// assignmentData is the JSONB payload of the program_assignments table.
type assignmentData struct {
	StartDate string `json:"startDate,omitempty"`
	Status    string `json:"status,omitempty"`
	Note      string `json:"note,omitempty"`
}

var assignmentSelect = `
	SELECT a.id, a.program_id, a.user_id, a.data, a.created_at, a.updated_at,
	       coalesce(p.data->>'name', ''), coalesce(p.club_id::text, ''), coalesce(c.data->>'name', ''),
	       ` + displayFullName("u") + `, u.email, coalesce(u.data->>'handle', ''),
	       (SELECT count(*) FROM program_sets WHERE program_id = a.program_id),
	       (SELECT count(*) FROM set_logs WHERE assignment_id = a.id AND (data->>'done')::boolean IS TRUE)
	FROM program_assignments a
	JOIN programs p ON p.id = a.program_id
	-- LEFT: see programSelect. An assignment of a personal program has no club.
	LEFT JOIN clubs c ON c.id = p.club_id
	JOIN users u ON u.id = a.user_id`

func scanAssignment(row pgx.Row) (models.ProgramAssignment, error) {
	var a models.ProgramAssignment
	var raw []byte
	if err := row.Scan(&a.ID, &a.ProgramID, &a.UserID, &raw, &a.CreatedAt, &a.UpdatedAt,
		&a.ProgramName, &a.ClubID, &a.ClubName, &a.MemberName, &a.MemberEmail, &a.MemberHandle,
		&a.TotalSets, &a.CompletedSets); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.ProgramAssignment{}, ErrNotFound
		}
		return models.ProgramAssignment{}, err
	}
	var d assignmentData
	if err := json.Unmarshal(raw, &d); err != nil {
		return models.ProgramAssignment{}, err
	}
	a.StartDate = d.StartDate
	a.Status = d.Status
	a.Note = d.Note
	return a, nil
}

func scanAssignments(rows pgx.Rows) ([]models.ProgramAssignment, error) {
	defer rows.Close()
	assignments := []models.ProgramAssignment{}
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, a)
	}
	return assignments, rows.Err()
}

// Assign hands a program to a member. Re-assigning an existing pairing updates
// it rather than failing, so a coach can restart a block without first
// unassigning it.
func (s *ProgramStore) Assign(ctx context.Context, programID, userID, startDate, note string) (models.ProgramAssignment, error) {
	data, err := json.Marshal(assignmentData{
		StartDate: startDate, Status: models.AssignmentStatusActive, Note: note,
	})
	if err != nil {
		return models.ProgramAssignment{}, err
	}
	var id string
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO program_assignments (program_id, user_id, data) VALUES ($1, $2, $3)
		ON CONFLICT (program_id, user_id) DO UPDATE SET data = program_assignments.data || $3::jsonb, updated_at = now()
		RETURNING id
	`, programID, userID, data).Scan(&id); err != nil {
		return models.ProgramAssignment{}, err
	}
	return s.FindAssignment(ctx, id)
}

func (s *ProgramStore) FindAssignment(ctx context.Context, id string) (models.ProgramAssignment, error) {
	return scanAssignment(s.pool.QueryRow(ctx, assignmentSelect+` WHERE a.id = $1`, id))
}

// FindAssignmentFor returns a member's assignment of one program.
func (s *ProgramStore) FindAssignmentFor(ctx context.Context, programID, userID string) (models.ProgramAssignment, error) {
	return scanAssignment(s.pool.QueryRow(ctx, assignmentSelect+`
		WHERE a.program_id = $1 AND a.user_id = $2`, programID, userID))
}

// ListAssignmentsForUser returns the programs a member has been given.
func (s *ProgramStore) ListAssignmentsForUser(ctx context.Context, userID string) ([]models.ProgramAssignment, error) {
	rows, err := s.pool.Query(ctx, assignmentSelect+` WHERE a.user_id = $1 ORDER BY a.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	return scanAssignments(rows)
}

// ListAssignmentsForProgram returns everyone running a program, for its coach.
func (s *ProgramStore) ListAssignmentsForProgram(ctx context.Context, programID string) ([]models.ProgramAssignment, error) {
	rows, err := s.pool.Query(ctx, assignmentSelect+` WHERE a.program_id = $1 ORDER BY u.email`, programID)
	if err != nil {
		return nil, err
	}
	return scanAssignments(rows)
}

// SetAssignmentStatus marks a block active, done or archived.
func (s *ProgramStore) SetAssignmentStatus(ctx context.Context, id, status string) (models.ProgramAssignment, error) {
	patch, err := json.Marshal(map[string]any{"status": status})
	if err != nil {
		return models.ProgramAssignment{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE program_assignments SET data = data || $2::jsonb, updated_at = now() WHERE id = $1
	`, id, patch)
	if err != nil {
		return models.ProgramAssignment{}, err
	}
	if tag.RowsAffected() == 0 {
		return models.ProgramAssignment{}, ErrNotFound
	}
	return s.FindAssignment(ctx, id)
}

func (s *ProgramStore) Unassign(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM program_assignments WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- set logs ---

// setLogData is the JSONB payload of the set_logs table.
type setLogData struct {
	ActualReps  *int              `json:"actualReps,omitempty"`
	ActualRPE   *float64          `json:"actualRpe,omitempty"`
	ActualLoad  *float64          `json:"actualLoad,omitempty"`
	Beltless    bool              `json:"beltless,omitempty"`
	Comment     string            `json:"comment,omitempty"`
	Done        bool              `json:"done"`
	CompletedAt *time.Time        `json:"completedAt,omitempty"`
	VBT         *models.BarSetVBT `json:"vbt,omitempty"`
}

const setLogSelect = `SELECT id, assignment_id, set_id, user_id, data, created_at, updated_at FROM set_logs`

func scanSetLog(row pgx.Row) (models.SetLog, error) {
	var l models.SetLog
	var raw []byte
	if err := row.Scan(&l.ID, &l.AssignmentID, &l.SetID, &l.UserID, &raw, &l.CreatedAt, &l.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return models.SetLog{}, ErrNotFound
		}
		return models.SetLog{}, err
	}
	var d setLogData
	if err := json.Unmarshal(raw, &d); err != nil {
		return models.SetLog{}, err
	}
	l.ActualReps = d.ActualReps
	l.ActualRPE = d.ActualRPE
	l.ActualLoad = d.ActualLoad
	l.Beltless = d.Beltless
	l.Comment = d.Comment
	l.Done = d.Done
	l.CompletedAt = d.CompletedAt
	l.VBT = d.VBT
	return l, nil
}

// SetLogFields is one member's feedback on one prescribed set.
type SetLogFields struct {
	ActualReps *int
	ActualRPE  *float64
	ActualLoad *float64
	Beltless   bool
	Comment    string
	Done       bool
	VBT        *models.BarSetVBT
}

// LogSet records (or replaces) what a member did on a set.
func (s *ProgramStore) LogSet(ctx context.Context, assignmentID, setID, userID string, f SetLogFields) (models.SetLog, error) {
	payload := setLogData{
		ActualReps: f.ActualReps, ActualRPE: f.ActualRPE, ActualLoad: f.ActualLoad,
		Beltless: f.Beltless, Comment: f.Comment, Done: f.Done, VBT: f.VBT,
	}
	if f.Done {
		now := time.Now().UTC()
		payload.CompletedAt = &now
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return models.SetLog{}, err
	}

	// The VBT summary survives an edit. Logging a comment or correcting the
	// reps re-sends the log without the velocity reading (the clients only carry
	// it straight off a recording), and a plain `data = $4` would then wipe it
	// from the export. So when the incoming payload has no vbt, the existing
	// one is carried over; the only thing that replaces it is a fresh recording,
	// which does send a vbt. `?` tests key presence, and the field is omitempty,
	// so the key is there exactly when a reading was sent.
	var id string
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO set_logs (assignment_id, set_id, user_id, data) VALUES ($1, $2, $3, $4)
		ON CONFLICT (assignment_id, set_id) DO UPDATE SET data =
			CASE
				WHEN $4::jsonb ? 'vbt' THEN $4::jsonb
				WHEN set_logs.data ? 'vbt' THEN $4::jsonb || jsonb_build_object('vbt', set_logs.data -> 'vbt')
				ELSE $4::jsonb
			END,
			updated_at = now()
		RETURNING id
	`, assignmentID, setID, userID, data).Scan(&id); err != nil {
		return models.SetLog{}, err
	}
	return scanSetLog(s.pool.QueryRow(ctx, setLogSelect+` WHERE id = $1`, id))
}

// SetVBT writes only the velocity-tracker reading onto a set's log, leaving
// every other field - the reps, the load, the comment, whether it is done -
// exactly as it was. Recording a set is a statement about the bar's speed, not
// about the weight the member typed or the reps they counted, so it touches the
// vbt subtree alone (and creates a log carrying just that when there was none).
func (s *ProgramStore) SetVBT(ctx context.Context, assignmentID, setID, userID string, vbt models.BarSetVBT) (models.SetLog, error) {
	raw, err := json.Marshal(vbt)
	if err != nil {
		return models.SetLog{}, err
	}
	var id string
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO set_logs (assignment_id, set_id, user_id, data)
		VALUES ($1, $2, $3, jsonb_build_object('vbt', $4::jsonb))
		ON CONFLICT (assignment_id, set_id) DO UPDATE
		SET data = set_logs.data || jsonb_build_object('vbt', $4::jsonb), updated_at = now()
		RETURNING id
	`, assignmentID, setID, userID, raw).Scan(&id); err != nil {
		return models.SetLog{}, err
	}
	return scanSetLog(s.pool.QueryRow(ctx, setLogSelect+` WHERE id = $1`, id))
}

// SessionBarSets is the most recent velocity reading of each competition lift
// the member recorded inside a training session, shaped as bar sets the fitness
// page merges with its other sources (a connected tracker, a direct fitness-data
// recording). The lift is the set's exercise category, so only the three main
// lifts surface; recency is when the sensor read the set, newest kept per lift.
func (s *ProgramStore) SessionBarSets(ctx context.Context, userID string) ([]models.BarSet, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sl.data->'vbt',
		       e.data->>'category',
		       COALESCE((sl.data->'vbt'->>'recordedAt')::timestamptz, sl.updated_at)
		FROM set_logs sl
		JOIN program_sets ps ON ps.id = sl.set_id
		JOIN exercises e ON e.id = ps.exercise_id
		WHERE sl.user_id = $1
		  AND sl.data ? 'vbt'
		  AND e.data->>'category' IN ('squat', 'bench', 'deadlift')
		ORDER BY COALESCE((sl.data->'vbt'->>'recordedAt')::timestamptz, sl.updated_at) DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := map[string]bool{}
	var sets []models.BarSet
	for rows.Next() {
		var raw []byte
		var lift string
		var at time.Time
		if err := rows.Scan(&raw, &lift, &at); err != nil {
			return nil, err
		}
		var vbt models.BarSetVBT
		if err := json.Unmarshal(raw, &vbt); err != nil || len(vbt.RepVelocities) == 0 {
			continue
		}
		if seen[lift] {
			continue
		}
		seen[lift] = true
		sets = append(sets, models.BarSet{
			Lift:          lift,
			Source:        "session",
			WeightKg:      vbt.WeightKg,
			Reps:          vbt.Reps,
			MeanVelocity:  vbt.MeanVelocity,
			PeakVelocity:  vbt.PeakVelocity,
			RepVelocities: vbt.RepVelocities,
			PerformedAt:   at,
		})
	}
	return sets, rows.Err()
}

// SetDayDone marks every set of one session done, or not done.
//
// It writes the flag and nothing else: an RPE the member already picked, the
// weight they typed and the note they left all survive, because ticking off a
// session is a statement about having done it, not about forgetting how it
// went. A set with no log yet gets one carrying just the flag.
//
// One statement rather than a request per set: a session is a dozen sets, and
// a member tapping "done" on a day should not be waiting on twelve round
// trips - nor end up half-marked if one of them fails.
func (s *ProgramStore) SetDayDone(ctx context.Context, assignmentID, dayID, userID string, done bool) (int, error) {
	var completedAt any
	if done {
		completedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	tag, err := s.pool.Exec(ctx, `
		INSERT INTO set_logs (assignment_id, set_id, user_id, data)
		SELECT $1, ps.id, $3, jsonb_build_object('done', $4::boolean, 'completedAt', $5::text)
		FROM program_sets ps
		WHERE ps.day_id = $2
		ON CONFLICT (assignment_id, set_id) DO UPDATE
		SET data = set_logs.data || jsonb_build_object('done', $4::boolean, 'completedAt', $5::text),
		    updated_at = now()
	`, assignmentID, dayID, userID, done, completedAt)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// DeleteSetLog clears a member's feedback on a set.
func (s *ProgramStore) DeleteSetLog(ctx context.Context, assignmentID, setID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM set_logs WHERE assignment_id = $1 AND set_id = $2`, assignmentID, setID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListLogsForAssignment returns a member's logs keyed by set id, for rendering
// a whole program with its feedback in one pass.
func (s *ProgramStore) ListLogsForAssignment(ctx context.Context, assignmentID string) (map[string]models.SetLog, error) {
	rows, err := s.pool.Query(ctx, setLogSelect+` WHERE assignment_id = $1`, assignmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	logs := map[string]models.SetLog{}
	for rows.Next() {
		l, err := scanSetLog(rows)
		if err != nil {
			return nil, err
		}
		logs[l.SetID] = l
	}
	return logs, rows.Err()
}

// ListFeedbackForClub is the coach's inbox: every set one of their members left
// a comment or a perceived RPE on, newest first.
func (s *ProgramStore) ListFeedbackForClub(ctx context.Context, clubID string, page, size int) ([]models.SetFeedback, int, error) {
	limit, offset := clampPage(page, size, 100)

	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM set_logs sl
		JOIN program_assignments a ON a.id = sl.assignment_id
		JOIN programs p ON p.id = a.program_id
		WHERE p.club_id = $1
		  AND (coalesce(sl.data->>'comment', '') <> '' OR sl.data->>'actualRpe' IS NOT NULL)
	`, clubID).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT sl.id, sl.assignment_id, sl.set_id, sl.user_id, sl.data, sl.created_at, sl.updated_at,
		       `+displayFullName("u")+`,
		       coalesce(u.data->>'handle', ''), coalesce(u.data->>'picture', ''),
		       p.id, coalesce(p.data->>'name', ''),
		       coalesce((pd.data->>'week')::int, 0), coalesce((pd.data->>'day')::int, 0),
		       coalesce(e.data->>'slug', ''), coalesce(e.data->'labels', '{}'::jsonb),
		       coalesce((ps.data->>'reps')::int, 0), ps.data->>'rpe'
		FROM set_logs sl
		JOIN program_assignments a ON a.id = sl.assignment_id
		JOIN programs p ON p.id = a.program_id
		JOIN program_sets ps ON ps.id = sl.set_id
		JOIN program_days pd ON pd.id = ps.day_id
		JOIN exercises e ON e.id = ps.exercise_id
		JOIN users u ON u.id = sl.user_id
		WHERE p.club_id = $1
		  AND (coalesce(sl.data->>'comment', '') <> '' OR sl.data->>'actualRpe' IS NOT NULL)
		ORDER BY sl.updated_at DESC
		LIMIT $2 OFFSET $3
	`, clubID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	feedback := []models.SetFeedback{}
	for rows.Next() {
		var f models.SetFeedback
		var raw, labels []byte
		var prescribedRPE *string
		if err := rows.Scan(&f.ID, &f.AssignmentID, &f.SetID, &f.UserID, &raw, &f.CreatedAt, &f.UpdatedAt,
			&f.MemberName, &f.MemberHandle, &f.MemberPicture, &f.ProgramID, &f.ProgramName,
			&f.Week, &f.Day, &f.ExerciseSlug, &labels, &f.PrescribedReps, &prescribedRPE); err != nil {
			return nil, 0, err
		}
		var d setLogData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, 0, err
		}
		if err := json.Unmarshal(labels, &f.Labels); err != nil {
			return nil, 0, err
		}
		f.ActualReps = d.ActualReps
		f.ActualRPE = d.ActualRPE
		f.ActualLoad = d.ActualLoad
		f.Beltless = d.Beltless
		f.Comment = d.Comment
		f.Done = d.Done
		f.CompletedAt = d.CompletedAt
		f.VBT = d.VBT
		if prescribedRPE != nil {
			if parsed, err := parseFloat(*prescribedRPE); err == nil {
				f.PrescribedRPE = &parsed
			}
		}
		feedback = append(feedback, f)
	}
	return feedback, total, rows.Err()
}

// Count is the programs gauge.
func (s *ProgramStore) Count(ctx context.Context) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM programs`).Scan(&count)
	return count, err
}
