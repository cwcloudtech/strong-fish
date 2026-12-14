package handlers

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
)

// The coach's roster view: for every athlete they supervise, that athlete's most
// recently recorded training session and its feedback — the data behind a "give
// me the last session of all my athletes" request, which the assistant renders
// as a per-athlete markdown table (see roster.skill.md and the
// athletes_last_sessions tool).
//
// It composes the existing per-athlete reads rather than a new aggregate query:
// the clubs the caller may read member data in → their members → each member's
// latest logged session + its SessionFeedback. Programmes (days/sets) are read
// once and cached for the request, so athletes who share a block cost one read,
// not one each.

// athleteLastSession is one athlete with their last recorded session, or a null
// LastSession when they have never logged one.
type athleteLastSession struct {
	UserID      string       `json:"userId"`
	Name        string       `json:"name"`
	Handle      string       `json:"handle,omitempty"`
	Clubs       []string     `json:"clubs,omitempty"`
	LastSession *lastSession `json:"lastSession"`
}

// lastSession summarises one recorded training session for the roster table:
// enough to read a row and write a line of synthesis, not the whole block.
type lastSession struct {
	Date         string                `json:"date"`
	AssignmentID string                `json:"assignmentId"`
	ProgramName  string                `json:"programName,omitempty"`
	DayTitle     string                `json:"dayTitle,omitempty"`
	Week         int                   `json:"week,omitempty"`
	Day          int                   `json:"day,omitempty"`
	SetsLogged   int                   `json:"setsLogged"`
	SetsInDay    int                   `json:"setsInDay"`
	Lifts        []sessionLift         `json:"lifts,omitempty"`
	Comments     []string              `json:"comments,omitempty"`
	Feedback     *sessionFeedbackBrief `json:"feedback"`
}

type sessionLift struct {
	Exercise string  `json:"exercise"`
	Sets     int     `json:"sets"`
	TopE1RM  float64 `json:"topE1rm,omitempty"`
}

type sessionFeedbackBrief struct {
	Content   string `json:"content"`
	Author    string `json:"author,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
}

// maxRosterComments caps how many athlete set comments ride on one session, so a
// chatty log does not swamp the roster payload.
const maxRosterComments = 5

// programSummary is a programme's days and sets, read once per request.
type programSummary struct {
	dayByID map[string]models.ProgramDay
	setByID map[string]models.ProgramSet
	setsIn  map[string]int // sets per day id
}

// AthletesLastSessions is the coach's roster: every athlete in a club the caller
// may read member data in (owner/admin/nutritionist), each with their last
// recorded session and its feedback. An optional ?clubId= limits it to one club.
// A caller who coaches nobody gets an empty list, not an error.
func (h *TrainingHandler) AthletesLastSessions(w http.ResponseWriter, r *http.Request) {
	callerID, _ := middleware.UserIDFromContext(r.Context())
	clubFilter := strings.TrimSpace(r.URL.Query().Get("clubId"))

	clubs, err := h.clubs.ListForUser(r.Context(), callerID)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// Gather the athletes the caller may read, deduped across clubs; a member who
	// is in two of the caller's clubs is one athlete, with both club names.
	type athlete struct {
		name, handle string
		clubs        []string
	}
	byID := map[string]*athlete{}
	var order []string
	for _, club := range clubs {
		if clubFilter != "" && club.ID != clubFilter {
			continue
		}
		if !models.CanViewMemberData(club.Role) {
			continue
		}
		members, err := h.clubs.ListMembers(r.Context(), club.ID)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		for _, m := range members {
			if m.UserID == callerID {
				continue
			}
			a, ok := byID[m.UserID]
			if !ok {
				a = &athlete{name: m.Name, handle: m.Handle}
				byID[m.UserID] = a
				order = append(order, m.UserID)
			}
			a.clubs = append(a.clubs, club.Name)
		}
	}

	cache := map[string]programSummary{}
	out := make([]athleteLastSession, 0, len(order))
	for _, userID := range order {
		a := byID[userID]
		session, err := h.lastSessionFor(r.Context(), userID, cache)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		out = append(out, athleteLastSession{
			UserID: userID, Name: a.name, Handle: a.handle,
			Clubs: dedupStrings(a.clubs), LastSession: session,
		})
	}
	// Stable, readable order: athletes who trained most recently first, then the
	// ones with no session, each group by name - so the table reads top to bottom
	// as "who is training".
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := sessionDate(out[i].LastSession), sessionDate(out[j].LastSession)
		if di != dj {
			return di > dj
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"athletes":    out,
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
	})
}

// lastSessionFor is an athlete's most recently logged session across all their
// assignments, or nil when they have never logged a set.
func (h *TrainingHandler) lastSessionFor(ctx context.Context, userID string,
	cache map[string]programSummary) (*lastSession, error) {
	assignments, err := h.programs.ListAssignmentsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	var (
		bestAssignment models.ProgramAssignment
		bestLogs       map[string]models.SetLog
		bestProgram    programSummary
		bestDayID      string
		bestTime       time.Time
		found          bool
	)
	for _, assignment := range assignments {
		logs, err := h.programs.ListLogsForAssignment(ctx, assignment.ID)
		if err != nil {
			return nil, err
		}
		if len(logs) == 0 {
			continue
		}
		program, err := h.programSummary(ctx, assignment.ProgramID, cache)
		if err != nil {
			return nil, err
		}
		for setID, log := range logs {
			set, ok := program.setByID[setID]
			if !ok {
				continue
			}
			when := logTime(log)
			if !found || when.After(bestTime) {
				bestAssignment, bestLogs, bestProgram = assignment, logs, program
				bestDayID, bestTime, found = set.DayID, when, true
			}
		}
	}
	if !found {
		return nil, nil
	}

	day := bestProgram.dayByID[bestDayID]
	session := &lastSession{
		Date:         bestTime.UTC().Format("2006-01-02"),
		AssignmentID: bestAssignment.ID,
		ProgramName:  bestAssignment.ProgramName,
		DayTitle:     day.Title,
		Week:         day.Week,
		Day:          day.Day,
		SetsInDay:    bestProgram.setsIn[bestDayID],
	}

	// The sets logged on that day, folded into a per-lift summary and the
	// athlete's own comments.
	lifts := map[string]*sessionLift{}
	var liftOrder []string
	for setID, log := range bestLogs {
		set, ok := bestProgram.setByID[setID]
		if !ok || set.DayID != bestDayID {
			continue
		}
		session.SetsLogged++
		name := exerciseDisplay(set)
		lift, ok := lifts[name]
		if !ok {
			lift = &sessionLift{Exercise: name}
			lifts[name] = lift
			liftOrder = append(liftOrder, name)
		}
		lift.Sets++
		if log.E1RM > lift.TopE1RM {
			lift.TopE1RM = log.E1RM
		}
		if c := strings.TrimSpace(log.Comment); c != "" && len(session.Comments) < maxRosterComments {
			session.Comments = append(session.Comments, c)
		}
	}
	sort.Strings(liftOrder)
	for _, name := range liftOrder {
		session.Lifts = append(session.Lifts, *lifts[name])
	}

	// The latest reading of that session, when one has been generated.
	feedback, err := h.aiStore.FeedbackForAssignment(ctx, bestAssignment.ID)
	if err != nil {
		return nil, err
	}
	if readings := feedback[bestDayID]; len(readings) > 0 {
		latest := readings[0] // FeedbackForAssignment returns newest first
		session.Feedback = &sessionFeedbackBrief{
			Content: latest.Content, Author: latest.AuthorName,
			CreatedAt: latest.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return session, nil
}

// programSummary reads a programme's days and sets once per request.
func (h *TrainingHandler) programSummary(ctx context.Context, programID string,
	cache map[string]programSummary) (programSummary, error) {
	if s, ok := cache[programID]; ok {
		return s, nil
	}
	days, err := h.programs.ListDays(ctx, programID)
	if err != nil {
		return programSummary{}, err
	}
	sets, err := h.programs.ListSetsForProgram(ctx, programID)
	if err != nil {
		return programSummary{}, err
	}
	s := programSummary{
		dayByID: make(map[string]models.ProgramDay, len(days)),
		setByID: make(map[string]models.ProgramSet, len(sets)),
		setsIn:  map[string]int{},
	}
	for _, d := range days {
		s.dayByID[d.ID] = d
	}
	for _, set := range sets {
		s.setByID[set.ID] = set
		s.setsIn[set.DayID]++
	}
	cache[programID] = s
	return s, nil
}

// logTime is when a set was performed: the completion time when the athlete gave
// one, otherwise when the log row was written.
func logTime(log models.SetLog) time.Time {
	if log.CompletedAt != nil && !log.CompletedAt.IsZero() {
		return *log.CompletedAt
	}
	if !log.UpdatedAt.IsZero() {
		return log.UpdatedAt
	}
	return log.CreatedAt
}

// sessionDate is a session's date for sorting ("" sorts last, so athletes with no
// session fall to the bottom).
func sessionDate(s *lastSession) string {
	if s == nil {
		return ""
	}
	return s.Date
}

// exerciseDisplay is a set's exercise named for a human: a label if the catalogue
// has one (English then French then any), else its slug.
func exerciseDisplay(set models.ProgramSet) string {
	if len(set.ExerciseLabels) > 0 {
		for _, k := range []string{"en", "fr"} {
			if v := strings.TrimSpace(set.ExerciseLabels[k]); v != "" {
				return v
			}
		}
		for _, v := range set.ExerciseLabels {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return set.ExerciseSlug
}

// dedupStrings keeps the first of each value, order preserved.
func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
