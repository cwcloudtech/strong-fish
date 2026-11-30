package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"strong-fish-api/internal/ai"
	"strong-fish-api/internal/devicelink"
	"strong-fish-api/internal/healthsheet"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/programmd"
	"strong-fish-api/internal/programsheet"
	"strong-fish-api/internal/store"
	"strong-fish-api/internal/templates"
)

// How long a window the model is shown.
//
// Ninety days because that is both the provider's own ceiling and the span a
// trend is visible over: a fortnight of steps says what last week was like, a
// quarter says where somebody is going.
const healthFeedbackDays = 90

// How recent a reading has to be to travel with an exported sheet.
//
// A day, because that is how long the sheet it describes stays true: the
// numbers move daily, and a reading from last week printed under this week's
// charts would read as a comment on them. Nothing deletes the older one - it
// is still on screen, with its own date on it - it simply does not go into
// the document.
const healthReadingFresh = 24 * time.Hour

// nutritionContextDays is how many days of logged nutrition the chat is shown.
// A week rather than the single day the steps use: a food diary with one day in
// it has no average worth reading, where a week says what the member habitually
// eats and whether it sits above or below their target.
const nutritionContextDays = 7

// recentReadingAny is the AI's reading of this member's fitness data as the
// last section of the one export, or nil when there is none worth printing.
//
// The reading is stored under whichever provider it was generated from (the
// activity source), but the export is of everything, so it is looked for
// across every connected provider and the most recent fresh one is taken.
//
// Printed rather than generated: an export is not the place to spend
// somebody's tokens, and a reading that appeared only in the PDF would be one
// they never saw on screen.
func (h *DeviceHandler) recentReadingAny(r *http.Request, userID string,
	linked map[string]bool, locale string) *programsheet.Section {
	var newest models.HealthFeedback
	have := false
	for _, provider := range h.providers {
		if !linked[provider.Name()] {
			continue
		}
		stored, err := h.ai.connections.FindHealthFeedback(r.Context(), userID, provider.Name())
		if err != nil || time.Since(stored.UpdatedAt) > healthReadingFresh {
			continue
		}
		if !have || stored.UpdatedAt.After(newest.UpdatedAt) {
			newest, have = stored, true
		}
	}
	if !have {
		return nil
	}
	return readingSection(newest, locale)
}

// readingSection turns a stored reading into the sheet section, or nil when its
// body is empty.
func readingSection(stored models.HealthFeedback, locale string) *programsheet.Section {
	rows := []programsheet.Line{}
	for _, line := range programsheet.PlainLines(stored.Content) {
		rows = append(rows, programsheet.Line{Cells: []string{line}})
	}
	if len(rows) == 0 {
		return nil
	}
	// Which subscription produced it and when, under the reading it belongs
	// to - the same credit the screen shows.
	rows = append(rows, programsheet.Line{Cells: []string{
		programsheet.GeneratedBy(locale, creditName(stored.Connection, stored.Model), stored.UpdatedAt),
	}})

	// The label is the column's header rather than the section's: every
	// renderer here draws a heading *and* a header row, and two lines saying
	// "AI feedback" is one too many.
	return &programsheet.Section{
		Columns: []programsheet.Column{{Header: programsheet.Heading(locale, "aiFeedback"), Weight: 1}},
		Rows:    rows,
	}
}

// HealthFeedback is the stored reading of the member's health data.
func (h *DeviceHandler) HealthFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.readUserID(w, r)
	if !ok {
		return
	}

	provider, ok := h.provider(w, r)
	if !ok {
		return
	}

	feedback, err := h.ai.connections.FindHealthFeedback(r.Context(), userID, provider.Name())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, feedback)
}

// DeleteHealthFeedback removes it.
func (h *DeviceHandler) DeleteHealthFeedback(w http.ResponseWriter, r *http.Request) {
	userID, _ := middleware.UserIDFromContext(r.Context())

	provider, ok := h.provider(w, r)
	if !ok {
		return
	}
	if err := h.ai.connections.DeleteHealthFeedback(r.Context(), userID, provider.Name()); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GenerateHealthFeedback asks the model to read the last ninety days.
//
// Asked for as often as the member likes, through whichever subscription they
// pick on the button. The reading replaces the one before it rather than
// joining it: the subject is a rolling ninety-day window, so an older reading
// of it is not a second opinion but a description of a window that has
// moved.
//
// What it is shown is the member's own health sheet, rendered as markdown -
// the same document the export produces, from the same tables. One
// description of what a health sheet contains, so the reading cannot be about
// something other than what the member can see.
func (h *DeviceHandler) GenerateHealthFeedback(w http.ResponseWriter, r *http.Request) {
	// userID is whose data is read and whose reading is saved - the athlete.
	// sessionID is who asked and whose AI subscription pays - the athlete, or a
	// coach or nutritionist reviewing them out of their own key. adviseUserID
	// refuses public access: a public profile is read-only, not generatable.
	userID, ok := h.adviseUserID(w, r)
	if !ok {
		return
	}
	sessionID, _ := middleware.UserIDFromContext(r.Context())

	found, ok := h.provider(w, r)
	if !ok {
		return
	}
	provider, ok := found.(devicelink.ActivityProvider)
	if !ok {
		writeError(w, http.StatusNotFound, "This provider has no activity data", CodeNotFound)
		return
	}
	if !provider.Enabled() {
		writeError(w, http.StatusNotImplemented,
			"This integration is not enabled on this server", CodeDeviceUnavailable)
		return
	}

	link, err := h.links.Find(r.Context(), userID, provider.Name())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "No account connected", CodeDeviceNotConnected)
			return
		}
		writeStoreError(w, err)
		return
	}

	days := healthFeedbackDays
	if max := provider.MaxRangeDays(); days > max {
		days = max
	}

	steps, heart, err := h.healthSeries(r, provider, link, days)
	if err != nil {
		h.writeProviderError(w, err, provider.Name())
		return
	}

	locale := "en"
	if user, err := h.users.FindByID(r.Context(), userID); err == nil {
		locale = localeOf(user, r)
	}

	// The same sheet the export produces, so the reading is of everything the
	// member can see and export - steps, heart rate, body composition and the
	// bar-speed charts - not just the activity numbers.
	sections := healthsheet.AllSections(steps, heart,
		h.exportNutrition(r, userID, days), h.computeTargets(r, userID),
		h.exportBodyComposition(r, userID), h.exportSleep(r, userID), h.BarSpeedSets(r, userID), locale, models.EffortMetricRPE)
	sheet := programmd.RenderTables(
		healthsheet.Title(h.memberName(r.Context(), userID), locale),
		healthsheet.Subtitle(steps, heart, locale),
		sections,
		"")

	// The member's profile, maxes and current block travel with the sheet, so a
	// reading can weigh their strength against their bodyweight - which is what
	// the cut/bulk and competition-category advice rests on.
	system := templates.CoachSkill + "\n\n" + templates.HealthSkill
	if context := h.ai.memberStrengthContext(r, userID, locale); context != "" {
		system += "\n\n" + context
	}
	system += "\n\n" + LanguageRule(locale)

	answer, ok := h.ai.ask(w, r, sessionID, r.URL.Query().Get("connectionId"), "health", ai.Request{
		System:   system,
		Messages: turnsOf([]models.ChatMessage{{Role: models.ChatRoleUser, Message: sheet}}),
	})
	if !ok {
		return
	}

	connection, _ := h.ai.usable(r, sessionID, r.URL.Query().Get("connectionId"))
	saved, err := h.ai.connections.SaveHealthFeedback(r.Context(), userID, models.HealthFeedback{
		Source: provider.Name(), Content: answer.Message,
		Provider: connection.Provider, Model: answer.Model, Days: days,
		Connection: connection.Name,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

// FitnessContext is the member's fitness data for the chat coach, as markdown,
// or "" when nothing can be read: their last twenty-four hours of steps and
// heart rate, their latest body composition, and the last bar-speed set of
// each lift.
//
// Handed to the chat so a question is answered against what the member has
// actually done - "should I train tonight" reads differently after twelve
// thousand steps than after four hundred, and "is my deadlift speed off"
// cannot be answered without the bar-speed set in front of it.
//
// A live read on every question, like every other use of this data - nothing
// here is stored (see DeviceLinks). Each part is optional: a member with only a
// scale or only a tracker still has something worth handing the chat. Any
// failure is silence rather than a failed answer: the chat must not stop
// working because a watch's API is down.
func (h *DeviceHandler) FitnessContext(r *http.Request, userID, locale string) string {
	connected, err := h.links.ListProviders(r.Context(), userID)
	if err != nil || len(connected) == 0 {
		return ""
	}
	linked := map[string]bool{}
	for _, name := range connected {
		linked[name] = true
	}

	// Steps and heart rate over the last day, from the activity source when
	// there is one; left empty otherwise, and AllSections drops the empty part.
	var (
		steps models.StepSeries
		heart *models.HeartSeries
	)
	// Steps are the larger of Google Health and Garmin for the day; heart rate -
	// and the steps, when neither of those two is connected - from the activity
	// source.
	steps = h.dailyStepsMax(r, userID, linked, 1)
	if name := devicelink.ActivitySource(h.providers, linked); name != "" {
		if found, ok := devicelink.Find(h.providers, name); ok {
			if provider, ok := found.(devicelink.ActivityProvider); ok && provider.Enabled() {
				if link, err := h.links.Find(r.Context(), userID, name); err == nil {
					if s, hh, err := h.healthSeries(r, provider, link, 1); err == nil {
						heart = hh
						if len(steps.Days) == 0 {
							steps = s
						}
					} else {
						slog.Warn("chat context: health data unavailable", "provider", name, "error", err)
					}
				}
			}
		}
	}

	sections := healthsheet.AllSections(steps, heart,
		h.exportNutrition(r, userID, nutritionContextDays), h.computeTargets(r, userID),
		h.exportBodyComposition(r, userID), h.exportSleep(r, userID), h.BarSpeedSets(r, userID), locale, models.EffortMetricRPE)
	if len(sections) == 0 {
		return ""
	}

	// No title: this goes under a heading the caller writes, beside the
	// member's other sections.
	subtitle := ""
	if len(steps.Days) > 0 {
		subtitle = healthsheet.Subtitle(steps, heart, locale)
	}
	return programmd.RenderTables("", subtitle, sections, "")
}

// SleepContext is the week of sleep on its own, for an AI reading that is not
// the whole fitness page - a session review, where how the athlete has been
// sleeping bears on the session but their steps and body fat do not. A short
// list a night a line, or "" when there is no recent sleep to read.
func (h *DeviceHandler) SleepContext(r *http.Request, userID, locale string) string {
	week := h.exportSleep(r, userID)
	if week == nil || !week.Recorded() {
		return ""
	}
	lines := make([]string, 0, len(week.Days))
	for _, day := range week.Days {
		if day.AsleepMin <= 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: %s (%s)", day.Date, formatSleepHM(day.AsleepMin), day.Status))
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("## Sleep (last 7 nights, from %s)\n\n%s", week.Provider, strings.Join(lines, "\n"))
}

// formatSleepHM writes minutes as "7h12".
func formatSleepHM(minutes int) string {
	return fmt.Sprintf("%dh%02d", minutes/60, minutes%60)
}
