package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"strong-fish-api/internal/models"
)

// These tests execute every query in this package against a real PostgreSQL,
// because a whole class of bug here is invisible to the compiler and to every
// other test: a column that doesn't exist, a syntax error, and above all a
// parameter whose type Postgres infers differently than intended.
//
// That last one shipped. GET /v1/messages returned 500 with "operator does not
// exist: uuid = text" because one query compared $1 to a uuid column in one
// place and to a ::text cast in another; pgx sends a Go string untyped, so
// Postgres picked text for the whole statement and the uuid comparison failed.
// Nothing but running it could have caught that.
//
// They are skipped unless SF_TEST_DATABASE_URL points at a migrated database,
// so `go test ./...` still passes with no infrastructure:
//
//	docker run -d --name sf-test-db -e POSTGRES_USER=strongfish \
//	  -e POSTGRES_PASSWORD=strongfish -e POSTGRES_DB=strongfish \
//	  -p 15432:5432 postgres:16-alpine
//	docker run --rm -v "$PWD/../sf-db:/flyway/sql" flyway/flyway:10-alpine \
//	  -url=jdbc:postgresql://host.docker.internal:15432/strongfish \
//	  -user=strongfish -password=strongfish migrate
//	SF_TEST_DATABASE_URL='postgres://strongfish:strongfish@localhost:15432/strongfish?sslmode=disable' \
//	  go test ./internal/store/
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("SF_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("SF_TEST_DATABASE_URL not set; skipping the SQL tests")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("pinging: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// seedUser creates an account to run the queries as. Every row it makes is
// removed afterwards, so the tests can run against a database that already has
// data in it without disturbing it.
func seedUser(t *testing.T, pool *pgxpool.Pool, email string) string {
	t.Helper()
	ctx := context.Background()

	var id string
	err := pool.QueryRow(ctx, `
		INSERT INTO users (email, data) VALUES ($1, '{"role":"confirmed"}'::jsonb) RETURNING id
	`, email).Scan(&id)
	if err != nil {
		t.Fatalf("seeding %s: %v", email, err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

// TestMessageQueries covers the conversation and block queries - the ones that
// broke. Each is asserted only to *execute*: the point is the SQL, and the
// behaviour is the handlers' business.
func TestMessageQueries(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	messages := NewMessageStore(pool)
	alice := seedUser(t, pool, "alice.sql@example.test")
	bob := seedUser(t, pool, "bob.sql@example.test")

	conversationID, err := messages.FindOrCreateConversation(ctx, alice, bob)
	if err != nil {
		t.Fatalf("FindOrCreateConversation: %v", err)
	}
	// Deriving it again must return the same row whichever way round the pair
	// is given - that is what the ordered member_a/member_b columns are for.
	again, err := messages.FindOrCreateConversation(ctx, bob, alice)
	if err != nil {
		t.Fatalf("FindOrCreateConversation reversed: %v", err)
	}
	if again != conversationID {
		t.Errorf("a pair produced two conversations: %s and %s", conversationID, again)
	}

	if _, err := messages.Send(ctx, conversationID, bob, MessageFields{
		Content: "Squat felt like RPE 8.",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	conversations, err := messages.ListConversations(ctx, alice)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(conversations) != 1 || conversations[0].Other.ID != bob {
		t.Fatalf("ListConversations = %+v, want one thread with bob", conversations)
	}
	if conversations[0].Unread != 1 {
		t.Errorf("unread = %d, want 1", conversations[0].Unread)
	}

	unread, err := messages.CountUnread(ctx, alice)
	if err != nil {
		t.Fatalf("CountUnread: %v", err)
	}
	if unread != 1 {
		t.Errorf("CountUnread = %d, want 1", unread)
	}

	if _, err := messages.ListMessages(ctx, conversationID, 0); err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if err := messages.MarkRead(ctx, conversationID, alice, time.Now().UTC()); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if _, _, err := messages.ConversationMembers(ctx, conversationID); err != nil {
		t.Fatalf("ConversationMembers: %v", err)
	}

	// Blocking has to take the thread out of both the list and the count -
	// that filtering lives in the same queries.
	if err := messages.Block(ctx, alice, bob); err != nil {
		t.Fatalf("Block: %v", err)
	}
	blocked, err := messages.IsBlockedEither(ctx, bob, alice)
	if err != nil || !blocked {
		t.Fatalf("IsBlockedEither = %t, %v; want true", blocked, err)
	}
	if conversations, err = messages.ListConversations(ctx, alice); err != nil {
		t.Fatalf("ListConversations after block: %v", err)
	} else if len(conversations) != 0 {
		t.Errorf("a blocked thread is still listed: %+v", conversations)
	}
	if _, err := messages.ListBlocks(ctx, alice); err != nil {
		t.Fatalf("ListBlocks: %v", err)
	}
	if _, err := messages.ListBlockedIDs(ctx, alice); err != nil {
		t.Fatalf("ListBlockedIDs: %v", err)
	}
	if err := messages.Unblock(ctx, alice, bob); err != nil {
		t.Fatalf("Unblock: %v", err)
	}
}

// TestReadQueriesExecute runs the rest of the package's read paths, including
// the ones reachable by a logged-out caller - where the "caller id" is an empty
// string or a placeholder uuid, which is its own way to get parameter typing
// wrong.
func TestReadQueriesExecute(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	users := NewUserStore(pool)
	clubs := NewClubStore(pool)
	events := NewEventStore(pool)
	social := NewSocialStore(pool)
	programs := NewProgramStore(pool)
	invitations := NewInvitationStore(pool)
	sessions := NewSessionStore(pool)

	caller := seedUser(t, pool, "caller.sql@example.test")

	checks := []struct {
		name string
		run  func() error
	}{
		{"SearchMembers/authenticated", func() error {
			_, _, err := users.SearchMembers(ctx, MemberSearch{Terms: "sql"}, caller, false)
			return err
		}},
		// Anonymous: callerID is "", compared against uuid columns through a
		// ::text cast. It must not error.
		{"SearchMembers/anonymous", func() error {
			_, _, err := users.SearchMembers(ctx, MemberSearch{Name: "a"}, "", false)
			return err
		}},
		{"SearchMembers/superadmin", func() error {
			_, _, err := users.SearchMembers(ctx, MemberSearch{Email: "a"}, caller, true)
			return err
		}},
		{"CountByRole", func() error { _, err := users.CountByRole(ctx); return err }},
		{"ListByIDs", func() error { _, err := users.ListByIDs(ctx, []string{caller}); return err }},
		{"ListCoachApplicants", func() error { _, err := users.ListCoachApplicants(ctx); return err }},
		{"CountCoachApplicants", func() error { _, err := users.CountCoachApplicants(ctx); return err }},
		{"ListSuperadminEmails", func() error { _, err := users.ListSuperadminEmails(ctx); return err }},
		{"FindByCalendarFeedToken", func() error {
			_, err := users.FindByCalendarFeedToken(ctx, "nope")
			if err == ErrNotFound {
				return nil
			}
			return err
		}},
		{"sessions.RecordVisit/member", func() error {
			_, err := sessions.RecordVisit(ctx, &caller, "203.0.113.7", time.Now().UTC())
			return err
		}},
		{"sessions.RecordVisit/anonymous", func() error {
			_, err := sessions.RecordVisit(ctx, nil, "203.0.113.8", time.Now().UTC())
			return err
		}},
		{"sessions.RecordVisit/oncePerDay", func() error {
			if _, err := sessions.RecordVisit(ctx, &caller, "203.0.113.20", time.Now().UTC()); err != nil {
				return err
			}
			recorded, err := sessions.RecordVisit(ctx, &caller, "203.0.113.20", time.Now().UTC())
			if err != nil {
				return err
			}
			if recorded {
				return errors.New("expected a same-day repeat visit to be a no-op")
			}
			return nil
		}},
		{"sessions.NeedsGeo", func() error { _, err := sessions.NeedsGeo(ctx, "203.0.113.7"); return err }},
		{"sessions.SetGeo", func() error {
			return sessions.SetGeo(ctx, "203.0.113.7", map[string]string{"country": "France", "city": "Lyon"})
		}},
		{"sessions.IsIpBanned", func() error { _, err := sessions.IsIpBanned(ctx, "203.0.113.7"); return err }},
		{"sessions.ListByUser", func() error { _, err := sessions.ListByUser(ctx, caller); return err }},
		{"sessions.ListIps", func() error { _, err := sessions.ListIps(ctx, "", 0, 50); return err }},
		{"sessions.ListIps/term", func() error { _, err := sessions.ListIps(ctx, "203.0", 0, 50); return err }},
		{"sessions.Stats", func() error { _, err := sessions.Stats(ctx); return err }},
		{"sessions.BanIp", func() error { return sessions.BanIp(ctx, "203.0.113.9", "test", caller) }},
		{"sessions.UnbanIp", func() error { return sessions.UnbanIp(ctx, "203.0.113.9") }},

		{"RelationTo", func() error { _, err := clubs.RelationTo(ctx, caller, caller); return err }},
		{"ListClubMateIDs", func() error { _, err := clubs.ListClubMateIDs(ctx, caller); return err }},
		{"clubs.Count", func() error { _, err := clubs.Count(ctx); return err }},
		{"ListForUser", func() error { _, err := clubs.ListForUser(ctx, caller); return err }},
		{"ListClubIDsForUser", func() error { _, err := clubs.ListClubIDsForUser(ctx, caller); return err }},

		{"events.ListVisible", func() error { _, err := events.ListVisible(ctx, nil, time.Now(), "", false); return err }},
		{"events.ListPublic", func() error { _, err := events.ListPublic(ctx, time.Time{}); return err }},

		{"ListFeed", func() error { _, _, err := social.ListFeed(ctx, caller, []string{}, 0, 20); return err }},
		{"ListDiscoverFeed/anonymous", func() error { _, _, err := social.ListDiscoverFeed(ctx, "", 0, 20); return err }},
		{"ListDiscoverFeed", func() error { _, _, err := social.ListDiscoverFeed(ctx, caller, 0, 20); return err }},
		// The shared-link path: a stranger with no session opening a post.
		{"FindPublicPost", func() error {
			_, err := social.FindPublicPost(ctx, "00000000-0000-0000-0000-000000000000")
			if err == ErrNotFound {
				return nil
			}
			return err
		}},
		{"ListProfilePosts/anonymous", func() error {
			_, _, err := social.ListProfilePosts(ctx, caller, "", []string{}, 0, 20)
			return err
		}},

		{"programs.Count", func() error { _, err := programs.Count(ctx); return err }},
		{"ListPendingForEmail", func() error {
			_, err := invitations.ListPendingForEmail(ctx, "nobody@example.test")
			return err
		}},
		{"CountPendingForEmail", func() error {
			_, err := invitations.CountPendingForEmail(ctx, "nobody@example.test")
			return err
		}},
	}

	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.run(); err != nil {
				t.Errorf("%v", err)
			}
		})
	}
}

// TestProfileVisibilitySQLMatchesTheModel guards the one rule that is written
// twice: models.CanSeeProfile decides a single profile, and SearchMembers
// re-implements it as SQL so paging stays correct. They have to agree.
func TestProfileVisibilitySQLMatchesTheModel(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	users := NewUserStore(pool)
	stranger := seedUser(t, pool, "stranger.sql@example.test")
	subject := seedUser(t, pool, "subject.sql@example.test")

	found := func(callerID string, superadmin bool) bool {
		results, _, err := users.SearchMembers(ctx,
			MemberSearch{Email: "subject.sql@example.test"}, callerID, superadmin)
		if err != nil {
			t.Fatalf("SearchMembers: %v", err)
		}
		for _, user := range results {
			if user.ID == subject {
				return true
			}
		}
		return false
	}

	for _, visibility := range []string{
		models.ProfileVisibilityPublic,
		models.ProfileVisibilityClubs,
		models.ProfileVisibilityPrivate,
	} {
		if _, err := users.merge(ctx, subject, map[string]any{"profileVisibility": visibility}); err != nil {
			t.Fatalf("setting visibility: %v", err)
		}

		// A stranger shares no club, so the model's answer depends only on the
		// level - and the SQL has to give the same one.
		relation := models.ViewerRelation{}
		want := models.CanSeeProfile(visibility, relation)
		if got := found(stranger, false); got != want {
			t.Errorf("visibility %q: SQL found=%t, CanSeeProfile=%t", visibility, got, want)
		}

		// The owner and a superadmin see it at every level.
		if !found(subject, false) {
			t.Errorf("visibility %q: the owner cannot find themselves", visibility)
		}
		if !found(stranger, true) {
			t.Errorf("visibility %q: a superadmin cannot find it", visibility)
		}
	}
}

// TestAnonymityHoldsAcrossQueries is the test the display_name.go rule exists
// for. A member who anonymizes must be their username *everywhere* a name is
// built - and those names are built in a dozen separate queries, any one of
// which could be missed without anything failing to compile.
func TestAnonymityHoldsAcrossQueries(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	users := NewUserStore(pool)
	messages := NewMessageStore(pool)

	watcher := seedUser(t, pool, "watcher.anon@example.test")
	subject := seedUser(t, pool, "subject.anon@example.test")

	real := ProfileFields{
		Name: "Marie", Surname: "Dubois",
		ProfileVisibility: models.ProfileVisibilityPublic,
	}
	if _, err := users.UpdateProfile(ctx, subject, real); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}

	// The handle follows the name while there is no username.
	before, err := users.FindByID(ctx, subject)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if before.Handle != "marie-dubois" {
		t.Errorf("handle = %q, want it derived from the name", before.Handle)
	}

	// Setting a username moves the handle to it.
	anonymized := real
	anonymized.Username = "ironfish"
	anonymized.Anonymous = true
	if _, err := users.UpdateProfile(ctx, subject, anonymized); err != nil {
		t.Fatalf("UpdateProfile anonymized: %v", err)
	}
	after, err := users.FindByID(ctx, subject)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if after.Handle != "ironfish" {
		t.Errorf("handle = %q, want the username", after.Handle)
	}
	// The real name is still stored - anonymity hides it, it does not destroy
	// it, and turning the option off has to give it back.
	if after.Name != "Marie" || after.Surname != "Dubois" {
		t.Errorf("the real name was lost: %q %q", after.Name, after.Surname)
	}

	// Every query that names somebody now has to say "ironfish".
	conversationID, err := messages.FindOrCreateConversation(ctx, watcher, subject)
	if err != nil {
		t.Fatalf("FindOrCreateConversation: %v", err)
	}
	if _, err := messages.Send(ctx, conversationID, subject, MessageFields{Content: "hello"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	conversations, err := messages.ListConversations(ctx, watcher)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(conversations) != 1 {
		t.Fatalf("expected one conversation, got %d", len(conversations))
	}
	if got := conversations[0].Other; got.Name != "ironfish" || got.Surname != "" {
		t.Errorf("conversation shows %q %q, want the username alone", got.Name, got.Surname)
	}

	sent, err := messages.ListMessages(ctx, conversationID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(sent) != 1 || sent[0].Sender.Name != "ironfish" || sent[0].Sender.Surname != "" {
		t.Errorf("message sender shows %+v, want the username alone", sent[0].Sender)
	}

	// Searching the real name must not find them: a search that matches on a
	// hidden name reveals who the username belongs to just as surely as
	// printing it would.
	for _, criteria := range []MemberSearch{
		{Terms: "Marie"},
		{Terms: "Dubois"},
		{Name: "Marie"},
		{Surname: "Dubois"},
		{Terms: "subject.anon@example.test"},
		{Email: "subject.anon@example.test"},
	} {
		results, _, err := users.SearchMembers(ctx, criteria, watcher, false)
		if err != nil {
			t.Fatalf("SearchMembers %+v: %v", criteria, err)
		}
		for _, user := range results {
			if user.ID == subject {
				t.Errorf("SearchMembers %+v found an anonymized member by their real identity", criteria)
			}
		}
	}

	// ...but the username still finds them, or nobody could be reached at all.
	found, _, err := users.SearchMembers(ctx, MemberSearch{Terms: "ironfish"}, watcher, false)
	if err != nil {
		t.Fatalf("SearchMembers by username: %v", err)
	}
	var seen bool
	for _, user := range found {
		if user.ID == subject {
			seen = true
			// The store returns the true record - hiding a name is the job of
			// the projection, so that is what is asserted here.
			if name, surname := user.DisplayName(); name != "ironfish" || surname != "" {
				t.Errorf("DisplayName = %q %q, want the username alone", name, surname)
			}
		}
	}
	if !seen {
		t.Error("an anonymized member cannot be found by their username")
	}

	// The club autocomplete follows the same rule.
	byEmail, err := users.SearchByEmail(ctx, "subject.anon@example.test", 10)
	if err != nil {
		t.Fatalf("SearchByEmail: %v", err)
	}
	for _, user := range byEmail {
		if user.ID == subject {
			t.Error("SearchByEmail found an anonymized member by their address")
		}
	}
}

// TestUsernameIsUnique covers the constraint the handle now depends on.
func TestUsernameIsUnique(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	users := NewUserStore(pool)
	first := seedUser(t, pool, "first.username@example.test")
	second := seedUser(t, pool, "second.username@example.test")

	fields := ProfileFields{Name: "A", Surname: "B", Username: "taken",
		ProfileVisibility: models.ProfileVisibilityPublic}
	if _, err := users.UpdateProfile(ctx, first, fields); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}

	// Case-insensitively taken: two names that read the same to a person must
	// not both exist.
	for _, candidate := range []string{"taken", "TAKEN", "Taken"} {
		taken, err := users.UsernameTaken(ctx, candidate, second)
		if err != nil {
			t.Fatalf("UsernameTaken(%q): %v", candidate, err)
		}
		if !taken {
			t.Errorf("UsernameTaken(%q) = false, want true", candidate)
		}
	}

	// Its own owner is not blocked by it, or nobody could ever re-save.
	taken, err := users.UsernameTaken(ctx, "taken", first)
	if err != nil {
		t.Fatalf("UsernameTaken for the owner: %v", err)
	}
	if taken {
		t.Error("an account is blocked by its own username")
	}
}

// TestSearchMatchesUsername covers the criterion added on top of name, surname
// and email.
//
// The username is deliberately matched for an anonymized account too, unlike
// the real name and the email: it is the name they chose to be known by, and
// the handle everybody can already see is derived from it. Hiding it would hide
// the only name such an account has.
func TestSearchMatchesUsername(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	users := NewUserStore(pool)
	caller := seedUser(t, pool, "searcher.sql@example.test")

	// Two accounts with usernames: one open, one anonymized. Both public, so
	// the visibility rules are not what is under test here.
	open := seedUser(t, pool, "open.sql@example.test")
	hidden := seedUser(t, pool, "hidden.sql@example.test")
	if _, err := users.merge(ctx, open, map[string]any{
		"name": "Marie", "surname": "Dubois", "username": "marie.d",
		"handle": "marie-d", "profileVisibility": models.ProfileVisibilityPublic,
	}); err != nil {
		t.Fatalf("seeding the open account: %v", err)
	}
	// The username deliberately shares nothing with the real name: one that
	// contained it ("ironthomas") would match a search for "Thomas" quite
	// correctly - through the username, not through the hidden name - and the
	// test would be unable to tell the two apart.
	if _, err := users.merge(ctx, hidden, map[string]any{
		"name": "Thomas", "surname": "Bernard", "username": "barbell42",
		"handle": "barbell42", "anonymous": true,
		"profileVisibility": models.ProfileVisibilityPublic,
	}); err != nil {
		t.Fatalf("seeding the anonymized account: %v", err)
	}

	finds := func(search MemberSearch, wanted string) bool {
		results, _, err := users.SearchMembers(ctx, search, caller, false)
		if err != nil {
			t.Fatalf("SearchMembers(%+v): %v", search, err)
		}
		for _, user := range results {
			if user.ID == wanted {
				return true
			}
		}
		return false
	}

	cases := []struct {
		name   string
		search MemberSearch
		target string
		want   bool
	}{
		// The dedicated criterion, and the free-text box.
		{"username criterion", MemberSearch{Username: "marie.d"}, open, true},
		{"username partially", MemberSearch{Username: "arie."}, open, true},
		{"terms match the username", MemberSearch{Terms: "marie.d"}, open, true},
		// The point of the new clause: the handle is a slug of the username, so
		// somebody searching what its owner actually typed used to find nothing.
		{"a username the handle does not spell", MemberSearch{Terms: "marie.d"}, open, true},
		{"a different username does not match", MemberSearch{Username: "someone-else"}, open, false},

		// An anonymized account is findable by its username - that is its name.
		{"an anonymized username is searchable", MemberSearch{Username: "barbell42"}, hidden, true},
		{"terms reach an anonymized username", MemberSearch{Terms: "barbell"}, hidden, true},
		// But still not by what it hid.
		{"an anonymized real name stays hidden", MemberSearch{Name: "Thomas"}, hidden, false},
		{"an anonymized email stays hidden", MemberSearch{Email: "hidden.sql"}, hidden, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := finds(c.search, c.target); got != c.want {
				t.Errorf("found = %t, want %t", got, c.want)
			}
		})
	}
}

// TestEventColorRoundTrips writes a colour, reads it back, and checks a junk
// one is dropped. The colour lives in the JSONB payload rather than a column,
// so nothing but a real write and read proves it survives the trip - and it
// ends up in a `style` attribute, which is why the junk case matters.
func TestEventColorRoundTrips(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	events := NewEventStore(pool)
	author := seedUser(t, pool, "colour-round-trip@example.com")

	fields := func(color string) EventFields {
		return EventFields{
			Title: "Regional meet", Kind: "competition", Color: color,
			Visibility: models.EventVisibilityPrivate, StartsAt: time.Now().Add(time.Hour),
		}
	}

	created, err := events.Create(ctx, author, fields("#1CB9F7"))
	if err != nil {
		t.Fatalf("creating: %v", err)
	}
	t.Cleanup(func() { _ = events.Delete(context.Background(), created.ID) })

	if created.Color != "#1cb9f7" {
		t.Fatalf("created colour = %q, want %q", created.Color, "#1cb9f7")
	}

	found, err := events.FindByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if found.Color != "#1cb9f7" {
		t.Fatalf("colour after a round trip = %q, want %q", found.Color, "#1cb9f7")
	}

	// A colour that isn't one must not reach the stylesheet the UI builds from
	// it, and an event that loses its colour is still an event.
	updated, err := events.Update(ctx, created.ID, fields("red; background: url(x)"))
	if err != nil {
		t.Fatalf("updating: %v", err)
	}
	if updated.Color != "" {
		t.Fatalf("junk colour survived as %q, want it dropped", updated.Color)
	}
}

// TestClearingOptionalEventFields covers a bug the colour work exposed: Update
// merges the new payload into the old one, so every field marked `omitempty`
// silently kept its previous value. Removing an event's location, its link or
// its end time did nothing at all.
//
// It also checks the event is still listed afterwards. An event with no end
// time used to have no `endsAt` key; it now has an empty one, and the listing
// filter reads coalesce(endsAt, startsAt) - which catches a missing key but
// not an empty string, so without a nullif the cleared event would silently
// drop out of every calendar.
func TestClearingOptionalEventFields(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	events := NewEventStore(pool)
	author := seedUser(t, pool, "clearing-fields@example.com")

	full := EventFields{
		Title: "Regional meet", Kind: "competition", Color: "#1cb9f7",
		Visibility: models.EventVisibilityPrivate, Description: "Bring your singlet",
		Location: "Lyon", URL: "https://example.com",
		StartsAt: time.Now().Add(time.Hour), EndsAt: time.Now().Add(3 * time.Hour),
	}
	created, err := events.Create(ctx, author, full)
	if err != nil {
		t.Fatalf("creating: %v", err)
	}
	t.Cleanup(func() { _ = events.Delete(context.Background(), created.ID) })

	cleared := full
	cleared.Description, cleared.Location, cleared.URL, cleared.Color = "", "", "", ""
	cleared.EndsAt = time.Time{}

	got, err := events.Update(ctx, created.ID, cleared)
	if err != nil {
		t.Fatalf("updating: %v", err)
	}
	for _, field := range []struct{ name, value string }{
		{"description", got.Description},
		{"location", got.Location},
		{"url", got.URL},
		{"color", got.Color},
	} {
		if field.value != "" {
			t.Errorf("%s = %q, want it cleared", field.name, field.value)
		}
	}
	if !got.EndsAt.IsZero() {
		t.Errorf("endsAt = %v, want it cleared", got.EndsAt)
	}

	listed, err := events.ListVisible(ctx, nil, time.Now(), author, false)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	found := false
	for _, event := range listed {
		if event.ID == created.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("an event with no end time dropped out of the listing")
	}
}

// TestPostVisibilityMoves covers moving a post between the public feed and a
// club. It asserts on who can *see* the post afterwards rather than on the
// stored label, because the two are separate: every feed query reads
// readability off the club_id column, and the visibility in the payload is
// only what the UI prints. A change that wrote one without the other would
// leave a post labelled private that everybody could still read.
func TestPostVisibilityMoves(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	social := NewSocialStore(pool)
	clubs := NewClubStore(pool)

	author := seedUser(t, pool, "visibility-author@example.com")
	outsider := seedUser(t, pool, "visibility-outsider@example.com")

	club, err := clubs.Create(ctx, author, ClubFields{Name: "Barbell club"})
	if err != nil {
		t.Fatalf("creating a club: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM clubs WHERE id = $1`, club.ID)
	})

	post, err := social.CreatePost(ctx, author, PostFields{
		Content: "Squat session", Visibility: models.VisibilityClub, ClubIDs: []string{club.ID},
	})
	if err != nil {
		t.Fatalf("creating a post: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM posts WHERE id = $1`, post.ID)
	})

	// An outsider has no clubs, so a club post is out of reach.
	seenBy := func() bool {
		visible, err := social.CanSeePost(ctx, post.ID, outsider, []string{})
		if err != nil {
			t.Fatalf("checking visibility: %v", err)
		}
		return visible
	}
	if seenBy() {
		t.Fatal("a club post was readable by somebody outside the club")
	}

	moved, err := social.UpdatePost(ctx, post.ID, author, PostFields{
		Content: "Squat session", Visibility: models.VisibilityPublic,
	})
	if err != nil {
		t.Fatalf("moving to public: %v", err)
	}
	if moved.Visibility != models.VisibilityPublic {
		t.Fatalf("visibility = %q, want %q", moved.Visibility, models.VisibilityPublic)
	}
	if !seenBy() {
		t.Fatal("a post moved to the public feed is still hidden: the club_id column did not follow")
	}

	// And back: making it club-only again must actually take it away.
	back, err := social.UpdatePost(ctx, post.ID, author, PostFields{
		Content: "Squat session", Visibility: models.VisibilityClub, ClubIDs: []string{club.ID},
	})
	if err != nil {
		t.Fatalf("moving back to the club: %v", err)
	}
	if back.Visibility != models.VisibilityClub {
		t.Fatalf("visibility = %q, want %q", back.Visibility, models.VisibilityClub)
	}
	if seenBy() {
		t.Fatal("a post made club-only again is still readable by an outsider")
	}
}

// TestEventAllDayRoundTrips checks the flag survives a write and a read, and -
// the part that matters - that turning it off again actually turns it off.
// It lives in the JSONB payload, which Update shallow-merges, so a `false`
// that serialized to nothing would leave the event stuck all-day forever.
func TestEventAllDayRoundTrips(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	events := NewEventStore(pool)
	author := seedUser(t, pool, "all-day@example.com")

	start := time.Now().Add(24 * time.Hour)
	created, err := events.Create(ctx, author, EventFields{
		Title: "Training camp", Kind: "training", AllDay: true,
		Visibility: models.EventVisibilityPrivate,
		StartsAt:   start, EndsAt: start.AddDate(0, 0, 3),
	})
	if err != nil {
		t.Fatalf("creating: %v", err)
	}
	t.Cleanup(func() { _ = events.Delete(context.Background(), created.ID) })

	if !created.AllDay {
		t.Fatal("allDay did not survive the write")
	}
	if !created.WholeDay() {
		t.Fatal("an all-day event must report itself as whole-day")
	}

	timed, err := events.Update(ctx, created.ID, EventFields{
		Title: "Training camp", Kind: "training", AllDay: false,
		Visibility: models.EventVisibilityPrivate,
		StartsAt:   start, EndsAt: start.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatalf("updating: %v", err)
	}
	if timed.AllDay {
		t.Fatal("an event switched back to a timed one is still marked all-day")
	}
}

// TestPostReachesEveryClubItWasSharedWith is the point of the join table: a
// coach who runs two clubs writes one note for both. It also covers the case
// that used to be a leak - deleting a club must take the post out of *that*
// club and leave it in the others, where the old cascading column deleted the
// post outright.
func TestPostReachesEveryClubItWasSharedWith(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	social := NewSocialStore(pool)
	clubs := NewClubStore(pool)

	author := seedUser(t, pool, "two-clubs-author@example.com")
	memberA := seedUser(t, pool, "two-clubs-a@example.com")
	memberB := seedUser(t, pool, "two-clubs-b@example.com")
	outsider := seedUser(t, pool, "two-clubs-outsider@example.com")

	clubA, err := clubs.Create(ctx, author, ClubFields{Name: "Club A"})
	if err != nil {
		t.Fatalf("creating club A: %v", err)
	}
	clubB, err := clubs.Create(ctx, author, ClubFields{Name: "Club B"})
	if err != nil {
		t.Fatalf("creating club B: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM clubs WHERE id = ANY($1)`,
			[]string{clubA.ID, clubB.ID})
	})

	post, err := social.CreatePost(ctx, author, PostFields{
		Content:    "Deload week for everyone",
		Visibility: models.VisibilityClub,
		ClubIDs:    []string{clubA.ID, clubB.ID},
	})
	if err != nil {
		t.Fatalf("creating the post: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM posts WHERE id = $1`, post.ID)
	})

	if len(post.ClubIDs) != 2 || len(post.ClubNames) != 2 {
		t.Fatalf("post carries %d clubs and %d names, want 2 of each", len(post.ClubIDs), len(post.ClubNames))
	}

	seenBy := func(who string, clubIDs []string) bool {
		visible, err := social.CanSeePost(ctx, post.ID, who, clubIDs)
		if err != nil {
			t.Fatalf("checking visibility: %v", err)
		}
		return visible
	}

	if !seenBy(memberA, []string{clubA.ID}) {
		t.Error("a member of the first club cannot see the post")
	}
	if !seenBy(memberB, []string{clubB.ID}) {
		t.Error("a member of the second club cannot see the post")
	}
	if seenBy(outsider, []string{}) {
		t.Error("somebody in neither club can see a club-only post")
	}

	// Deleting one club must not take the post with it.
	if _, err := pool.Exec(ctx, `DELETE FROM clubs WHERE id = $1`, clubA.ID); err != nil {
		t.Fatalf("deleting club A: %v", err)
	}
	if _, err := social.FindPost(ctx, post.ID, author); err != nil {
		t.Fatalf("the post did not survive its first club being deleted: %v", err)
	}
	if !seenBy(memberB, []string{clubB.ID}) {
		t.Error("the surviving club lost sight of the post")
	}
	// And the one whose club is gone must not inherit it.
	if seenBy(memberA, []string{}) {
		t.Error("a member of the deleted club can still see the post")
	}
	// Above all: losing a club must not turn a club-only post public, which is
	// why readability is decided by the label rather than by having no clubs.
	if seenBy(outsider, []string{}) {
		t.Error("a club-only post became public when one of its clubs was deleted")
	}
}

// TestSocialsRoundTripAndClear covers the accounts a member shows on their
// profile, and above all clearing one.
//
// The profile payload is written with a shallow merge, so the whole socials
// object is replaced on every save. That is what makes deleting one account
// work - and it is also what would silently wipe the other four if the update
// ever stopped sending them, so both directions are pinned here.
func TestSocialsRoundTripAndClear(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	users := NewUserStore(pool)
	id := seedUser(t, pool, "socials@example.com")

	fields := ProfileFields{
		Name: "Marie", Surname: "Dubois",
		ProfileVisibility: models.ProfileVisibilityPublic,
		Socials: models.Socials{
			// As somebody would actually fill it in: two names typed, one
			// address pasted, and a rank read off a page.
			Instagram:            "@marie.lifts",
			Bluesky:              "marie.bsky.social",
			OpenPowerlifting:     "https://www.openpowerlifting.org/u/mariedubois",
			OpenPowerliftingRank: "12th FR -84kg",
		},
	}
	if _, err := users.UpdateProfile(ctx, id, fields); err != nil {
		t.Fatalf("saving: %v", err)
	}

	saved, err := users.FindByID(ctx, id)
	if err != nil {
		t.Fatalf("re-reading: %v", err)
	}
	if saved.Socials.Instagram != "marie.lifts" {
		t.Errorf("instagram = %q, want the at stripped", saved.Socials.Instagram)
	}
	if saved.Socials.OpenPowerlifting != "mariedubois" {
		t.Errorf("openpowerlifting = %q, want the account out of the pasted URL", saved.Socials.OpenPowerlifting)
	}
	if saved.Socials.OpenPowerliftingRank != "12th FR -84kg" {
		t.Errorf("rank = %q", saved.Socials.OpenPowerliftingRank)
	}
	if saved.Socials.TikTok != "" || saved.Socials.X != "" {
		t.Errorf("networks nobody filled in came back as %q / %q", saved.Socials.TikTok, saved.Socials.X)
	}

	// Deleting one account leaves the others alone.
	fields.Socials.Instagram = ""
	if _, err := users.UpdateProfile(ctx, id, fields); err != nil {
		t.Fatalf("clearing one account: %v", err)
	}
	cleared, err := users.FindByID(ctx, id)
	if err != nil {
		t.Fatalf("re-reading after clearing: %v", err)
	}
	if cleared.Socials.Instagram != "" {
		t.Errorf("instagram = %q after being cleared; the merge kept the old value", cleared.Socials.Instagram)
	}
	if cleared.Socials.Bluesky != "marie.bsky.social" {
		t.Errorf("bluesky = %q; clearing one account took another with it", cleared.Socials.Bluesky)
	}
}

// TestExerciseLookupIgnoresCase covers the catalog lookup an upload goes
// through before it decides to create a movement.
//
// It has to run against a real database because every branch of it is SQL: the
// slug comparison, the alias array, and the labels object are three different
// JSONB constructs, and a query that reads one of them wrongly does not fail -
// it quietly reports "no such exercise" and the upload forks a duplicate that
// nobody notices until two "Highbar squat" rows are sitting in the autocomplete.
func TestExerciseLookupIgnoresCase(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	exercises := NewExerciseStore(pool)

	created, err := exercises.Create(ctx, ExerciseFields{
		Slug:     "Highbar-Squat",
		Aliases:  []string{"HB-Squat"},
		Labels:   map[string]string{"en": "Highbar squat", "fr": "Squat barre haute"},
		Category: models.CategorySquat,
		OneRMRef: models.CategorySquat,
	})
	if err != nil {
		t.Fatalf("seeding the catalog: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM exercises WHERE id = $1`, created.ID) })

	found := []struct{ name, query string }{
		{"the slug as stored", "Highbar-Squat"},
		{"the slug in another case", "highbar-squat"},
		{"an alias in another case", "hb-squat"},
		{"the english label", "Highbar Squat"},
		{"the french label", "SQUAT BARRE HAUTE"},
	}
	for _, tc := range found {
		t.Run(tc.name, func(t *testing.T) {
			match, err := exercises.FindByName(ctx, tc.query)
			if err != nil {
				t.Fatalf("FindByName(%q): %v", tc.query, err)
			}
			if match.ID != created.ID {
				t.Errorf("FindByName(%q) found %q, want the seeded entry", tc.query, match.Slug)
			}
		})
	}

	// A different movement is still a different movement.
	if _, err := exercises.FindByName(ctx, "Lowbar squat"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a movement that is not in the catalog was matched anyway: %v", err)
	}
	if _, err := exercises.FindByName(ctx, "   "); !errors.Is(err, ErrNotFound) {
		t.Errorf("a blank name matched something: %v", err)
	}
}

// TestSetDayDoneKeepsWhatWasLogged covers ticking off a whole session.
//
// The write is a single INSERT ... ON CONFLICT that merges a flag into
// whatever log each set already had, which is exactly the kind of statement
// that looks right and is not: a merge written the other way round replaces the
// payload, and the member's perceived RPEs vanish the moment they tap "done" on
// the day. That is invisible to the compiler and to every test that does not
// run the SQL.
func TestSetDayDoneKeepsWhatWasLogged(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	programs := NewProgramStore(pool)
	exercises := NewExerciseStore(pool)
	member := seedUser(t, pool, "day-done@example.com")

	squat, err := exercises.FindBySlug(ctx, "squat")
	if err != nil {
		t.Fatalf("the seeded catalog has no squat: %v", err)
	}

	rpe := 8.0
	program, err := programs.Create(ctx, NewProgram{
		AuthorID: member, Name: "Day done", Visibility: models.ProgramVisibilityPrivate,
		Days: []NewDay{{Week: 1, Day: 1, Sets: []NewSet{
			{ExerciseID: squat.ID, Position: 0, Reps: 5, RPE: &rpe, LoadMode: "rpe"},
			{ExerciseID: squat.ID, Position: 1, Reps: 5, RPE: &rpe, LoadMode: "rpe"},
		}}},
	})
	if err != nil {
		t.Fatalf("creating the program: %v", err)
	}
	t.Cleanup(func() { _ = programs.Delete(context.Background(), program.ID) })

	days, err := programs.ListDays(ctx, program.ID)
	if err != nil || len(days) != 1 {
		t.Fatalf("listing days: %v (%d days)", err, len(days))
	}
	sets, err := programs.ListSetsForDay(ctx, days[0].ID)
	if err != nil || len(sets) != 2 {
		t.Fatalf("listing sets: %v (%d sets)", err, len(sets))
	}

	assignment, err := programs.Assign(ctx, program.ID, member, "", "")
	if err != nil {
		t.Fatalf("assigning: %v", err)
	}

	// The member logged the first set the usual way before ticking off the day.
	felt := 9.0
	if _, err := programs.LogSet(ctx, assignment.ID, sets[0].ID, member, SetLogFields{
		ActualRPE: &felt, Comment: "heavier than it looked", Done: true,
	}); err != nil {
		t.Fatalf("logging a set: %v", err)
	}

	count, err := programs.SetDayDone(ctx, assignment.ID, days[0].ID, member, true)
	if err != nil {
		t.Fatalf("marking the day done: %v", err)
	}
	if count != len(sets) {
		t.Errorf("marked %d sets, want %d", count, len(sets))
	}

	logs, err := programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("re-reading the logs: %v", err)
	}
	for _, set := range sets {
		log, ok := logs[set.ID]
		if !ok {
			t.Fatalf("set %s has no log after the day was marked done", set.ID)
		}
		if !log.Done {
			t.Errorf("set %s is not marked done", set.ID)
		}
		if log.CompletedAt == nil {
			t.Errorf("set %s was marked done with no completion time", set.ID)
		}
	}
	if first := logs[sets[0].ID]; first.ActualRPE == nil || *first.ActualRPE != felt {
		t.Errorf("the perceived RPE was lost: %+v", first.ActualRPE)
	} else if first.Comment != "heavier than it looked" {
		t.Errorf("the comment was lost: %q", first.Comment)
	}

	// And back again: undone clears the flag and the completion time, and
	// still keeps what was logged.
	if _, err := programs.SetDayDone(ctx, assignment.ID, days[0].ID, member, false); err != nil {
		t.Fatalf("marking the day undone: %v", err)
	}
	logs, err = programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("re-reading the logs: %v", err)
	}
	for _, set := range sets {
		if log := logs[set.ID]; log.Done || log.CompletedAt != nil {
			t.Errorf("set %s is still done after being put back", set.ID)
		}
	}
	if first := logs[sets[0].ID]; first.ActualRPE == nil || *first.ActualRPE != felt {
		t.Error("undoing the day threw the perceived RPE away")
	}
}

// TestReimportKeepsAthleteLogs is the point of re-import: a coach re-uploads a
// tweaked file and the prescription is refreshed in place, so the perceived RPE
// and comments the athletes already saved stay attached to the sets they belong
// to. Matched sets keep their ids (and so their logs); only a set the new file
// genuinely dropped loses its log, and that loss is counted.
func TestReimportKeepsAthleteLogs(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	programs := NewProgramStore(pool)
	exercises := NewExerciseStore(pool)
	member := seedUser(t, pool, "reimport@example.com")

	squat, err := exercises.FindBySlug(ctx, "squat")
	if err != nil {
		t.Fatalf("the seeded catalog has no squat: %v", err)
	}
	set := func(pos, reps int, rpe float64) NewSet {
		r := rpe
		return NewSet{ExerciseID: squat.ID, Position: pos, Reps: reps, RPE: &r, LoadMode: "rpe"}
	}

	program, err := programs.Create(ctx, NewProgram{
		AuthorID: member, Name: "Reimport", Visibility: models.ProgramVisibilityPrivate,
		Days: []NewDay{{Week: 1, Day: 1, Sets: []NewSet{set(0, 5, 8), set(1, 5, 8)}}},
	})
	if err != nil {
		t.Fatalf("creating the program: %v", err)
	}
	t.Cleanup(func() { _ = programs.Delete(context.Background(), program.ID) })

	days, err := programs.ListDays(ctx, program.ID)
	if err != nil || len(days) != 1 {
		t.Fatalf("listing days: %v (%d days)", err, len(days))
	}
	original, err := programs.ListSetsForDay(ctx, days[0].ID)
	if err != nil || len(original) != 2 {
		t.Fatalf("listing sets: %v (%d sets)", err, len(original))
	}
	set0ID, set1ID := original[0].ID, original[1].ID

	assignment, err := programs.Assign(ctx, program.ID, member, "", "")
	if err != nil {
		t.Fatalf("assigning: %v", err)
	}
	felt0, felt1 := 9.0, 7.0
	if _, err := programs.LogSet(ctx, assignment.ID, set0ID, member, SetLogFields{ActualRPE: &felt0, Comment: "heavier than it looked", Done: true}); err != nil {
		t.Fatalf("logging set 0: %v", err)
	}
	if _, err := programs.LogSet(ctx, assignment.ID, set1ID, member, SetLogFields{ActualRPE: &felt1, Comment: "easy", Done: true}); err != nil {
		t.Fatalf("logging set 1: %v", err)
	}

	// Re-import A: the coach tweaked the reps and added a third set, and added a
	// whole second session. The two existing sets are updated in place.
	statsA, err := programs.Reimport(ctx, program.ID, "block.xlsx", []NewDay{
		{Week: 1, Day: 1, Sets: []NewSet{set(0, 3, 9), set(1, 8, 6), set(2, 10, 5)}},
		{Week: 1, Day: 2, Sets: []NewSet{set(0, 5, 8)}},
	})
	if err != nil {
		t.Fatalf("re-import A: %v", err)
	}
	if statsA != (ReimportStats{DaysAdded: 1, DaysUpdated: 1, SetsAdded: 2, SetsUpdated: 2}) {
		t.Errorf("re-import A stats = %+v", statsA)
	}

	// The two existing sets kept their ids, so their logs are still attached.
	afterA, err := programs.ListSetsForDay(ctx, days[0].ID)
	if err != nil || len(afterA) != 3 {
		t.Fatalf("day 1 after A: %v (%d sets)", err, len(afterA))
	}
	if afterA[0].ID != set0ID || afterA[1].ID != set1ID {
		t.Errorf("a matched set was recreated instead of updated: %s/%s want %s/%s",
			afterA[0].ID, afterA[1].ID, set0ID, set1ID)
	}
	if afterA[0].Reps != 3 || afterA[1].Reps != 8 {
		t.Errorf("the prescription was not refreshed: reps %d/%d want 3/8", afterA[0].Reps, afterA[1].Reps)
	}
	logs, err := programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("logs after A: %v", err)
	}
	if l := logs[set0ID]; l.ActualRPE == nil || *l.ActualRPE != felt0 || l.Comment != "heavier than it looked" {
		t.Errorf("set 0 log was lost or changed by the re-import: %+v", l)
	}
	if l := logs[set1ID]; l.ActualRPE == nil || *l.ActualRPE != felt1 {
		t.Errorf("set 1 log was lost by the re-import: %+v", l)
	}

	// Re-import B: the coach cut session 1 down to a single set and dropped
	// session 2. The dropped logged set is counted, and set 0's log - two
	// re-imports old now - still survives.
	statsB, err := programs.Reimport(ctx, program.ID, "block.xlsx", []NewDay{
		{Week: 1, Day: 1, Sets: []NewSet{set(0, 2, 10)}},
	})
	if err != nil {
		t.Fatalf("re-import B: %v", err)
	}
	if statsB != (ReimportStats{DaysUpdated: 1, DaysRemoved: 1, SetsUpdated: 1, SetsRemoved: 3, LoggedSetsRemoved: 1}) {
		t.Errorf("re-import B stats = %+v", statsB)
	}
	logs, err = programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("logs after B: %v", err)
	}
	if l := logs[set0ID]; l.ActualRPE == nil || *l.ActualRPE != felt0 {
		t.Errorf("set 0 log did not survive two re-imports: %+v", l)
	}
	if _, ok := logs[set1ID]; ok {
		t.Error("set 1 was removed, so its log should be gone")
	}
}

// TestLogSetKeepsVBTAcrossEdits pins the one thing a plain `data = $4` upsert
// gets wrong: a set logged from a bar-speed recording carries a VBT summary, and
// editing that set afterwards - adding a comment, correcting the reps - re-sends
// the log without the reading, because the clients only attach a VBT straight
// off a recording. A full replace then wipes it from the export. Only a fresh
// recording, which does send a VBT, may replace it. Invisible to the compiler
// and to any test that does not run the SQL.
func TestLogSetKeepsVBTAcrossEdits(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	programs := NewProgramStore(pool)
	exercises := NewExerciseStore(pool)
	member := seedUser(t, pool, "vbt-persist@example.com")

	squat, err := exercises.FindBySlug(ctx, "squat")
	if err != nil {
		t.Fatalf("the seeded catalog has no squat: %v", err)
	}
	rpe := 8.0
	program, err := programs.Create(ctx, NewProgram{
		AuthorID: member, Name: "VBT persist", Visibility: models.ProgramVisibilityPrivate,
		Days: []NewDay{{Week: 1, Day: 1, Sets: []NewSet{
			{ExerciseID: squat.ID, Position: 0, Reps: 5, RPE: &rpe, LoadMode: "rpe"},
		}}},
	})
	if err != nil {
		t.Fatalf("creating the program: %v", err)
	}
	t.Cleanup(func() { _ = programs.Delete(context.Background(), program.ID) })

	days, err := programs.ListDays(ctx, program.ID)
	if err != nil || len(days) != 1 {
		t.Fatalf("listing days: %v (%d days)", err, len(days))
	}
	sets, err := programs.ListSetsForDay(ctx, days[0].ID)
	if err != nil || len(sets) != 1 {
		t.Fatalf("listing sets: %v (%d sets)", err, len(sets))
	}
	assignment, err := programs.Assign(ctx, program.ID, member, "", "")
	if err != nil {
		t.Fatalf("assigning: %v", err)
	}
	setID := sets[0].ID

	// Logged from a recording: the set carries a VBT summary.
	five, three := 5, 3
	vbt := &models.BarSetVBT{
		Reps: 5, MeanVelocity: 0.42, PeakVelocity: 0.55, VelocityLoss: 18,
		RepVelocities: []float64{0.52, 0.48, 0.45, 0.43, 0.41},
	}
	if _, err := programs.LogSet(ctx, assignment.ID, setID, member, SetLogFields{
		ActualReps: &five, VBT: vbt,
	}); err != nil {
		t.Fatalf("logging the recorded set: %v", err)
	}

	// Editing the set - a comment, no recording - must not wipe the VBT.
	if _, err := programs.LogSet(ctx, assignment.ID, setID, member, SetLogFields{
		ActualReps: &five, Comment: "felt smooth", VBT: nil,
	}); err != nil {
		t.Fatalf("editing the set: %v", err)
	}
	logs, err := programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("re-reading the logs: %v", err)
	}
	kept := logs[setID]
	if kept.Comment != "felt smooth" {
		t.Errorf("the comment edit did not take: %q", kept.Comment)
	}
	if kept.VBT == nil {
		t.Fatal("editing the set wiped the VBT summary from the log")
	}
	if kept.VBT.MeanVelocity != vbt.MeanVelocity || len(kept.VBT.RepVelocities) != len(vbt.RepVelocities) {
		t.Errorf("the VBT summary changed on an edit: %+v", kept.VBT)
	}

	// A fresh recording is the one thing that replaces it.
	newVBT := &models.BarSetVBT{Reps: 3, MeanVelocity: 0.30, RepVelocities: []float64{0.34, 0.31, 0.25}}
	if _, err := programs.LogSet(ctx, assignment.ID, setID, member, SetLogFields{
		ActualReps: &three, VBT: newVBT,
	}); err != nil {
		t.Fatalf("re-recording the set: %v", err)
	}
	logs, err = programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("re-reading after re-record: %v", err)
	}
	if replaced := logs[setID]; replaced.VBT == nil || replaced.VBT.Reps != 3 || len(replaced.VBT.RepVelocities) != 3 {
		t.Errorf("a fresh recording did not replace the VBT: %+v", replaced.VBT)
	}
}

// TestSetVBTKeepsManualFields pins the whole point of the separate vbt write:
// recording a set at the sensor's own load and rep count must not touch the
// weight the member typed or the reps they logged. And the recording must then
// surface on the fitness page as a bar set for its lift.
func TestSetVBTKeepsManualFields(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	programs := NewProgramStore(pool)
	exercises := NewExerciseStore(pool)
	member := seedUser(t, pool, "vbt-fields@example.com")

	squat, err := exercises.FindBySlug(ctx, "squat")
	if err != nil {
		t.Fatalf("the seeded catalog has no squat: %v", err)
	}
	rpe := 8.0
	program, err := programs.Create(ctx, NewProgram{
		AuthorID: member, Name: "VBT fields", Visibility: models.ProgramVisibilityPrivate,
		Days: []NewDay{{Week: 1, Day: 1, Sets: []NewSet{
			{ExerciseID: squat.ID, Position: 0, Reps: 5, RPE: &rpe, LoadMode: "rpe"},
		}}},
	})
	if err != nil {
		t.Fatalf("creating the program: %v", err)
	}
	t.Cleanup(func() { _ = programs.Delete(context.Background(), program.ID) })

	days, _ := programs.ListDays(ctx, program.ID)
	sets, _ := programs.ListSetsForDay(ctx, days[0].ID)
	assignment, err := programs.Assign(ctx, program.ID, member, "", "")
	if err != nil {
		t.Fatalf("assigning: %v", err)
	}
	setID := sets[0].ID

	// The member logged the set at 70 kg for 5.
	seventy, five := 70.0, 5
	if _, err := programs.LogSet(ctx, assignment.ID, setID, member, SetLogFields{
		ActualLoad: &seventy, ActualReps: &five, Comment: "last set",
	}); err != nil {
		t.Fatalf("logging the set: %v", err)
	}

	// Then recorded it with the sensor at 60 kg, which read 4 reps.
	recorded := time.Now().UTC()
	if _, err := programs.SetVBT(ctx, assignment.ID, setID, member, models.BarSetVBT{
		Reps: 4, WeightKg: 60, MeanVelocity: 0.42, VelocityLoss: 18,
		RepVelocities: []float64{0.5, 0.46, 0.43, 0.40}, RecordedAt: recorded,
	}); err != nil {
		t.Fatalf("recording the set: %v", err)
	}

	logs, err := programs.ListLogsForAssignment(ctx, assignment.ID)
	if err != nil {
		t.Fatalf("re-reading: %v", err)
	}
	log := logs[setID]
	if log.ActualLoad == nil || *log.ActualLoad != 70 {
		t.Errorf("the recording overwrote the manual load: %+v", log.ActualLoad)
	}
	if log.ActualReps == nil || *log.ActualReps != 5 {
		t.Errorf("the recording overwrote the manual reps: %+v", log.ActualReps)
	}
	if log.Comment != "last set" {
		t.Errorf("the recording overwrote the comment: %q", log.Comment)
	}
	if log.VBT == nil || log.VBT.WeightKg != 60 || log.VBT.Reps != 4 {
		t.Fatalf("the vbt subtree is wrong: %+v", log.VBT)
	}

	// And it surfaces as the squat's bar set on the fitness page.
	barSets, err := programs.SessionBarSets(ctx, member)
	if err != nil {
		t.Fatalf("reading session bar sets: %v", err)
	}
	var squatSet *models.BarSet
	for i := range barSets {
		if barSets[i].Lift == "squat" {
			squatSet = &barSets[i]
		}
	}
	if squatSet == nil {
		t.Fatal("the recorded session set did not surface as a squat bar set")
	}
	if squatSet.WeightKg != 60 || squatSet.Reps != 4 || squatSet.Source != "session" {
		t.Errorf("the session bar set is wrong: %+v", squatSet)
	}
}

// TestStorageSharing covers the access list a shared bucket hangs off.
//
// Every question this feature asks is a query - who may upload here, who may
// play what is in it, what does the owner see in their sharing list - and each
// is a different JOIN over two tables that did not exist before V12. A wrong
// one does not fail: it quietly answers "no access" and somebody's coach
// cannot upload, or worse, answers "reader" to somebody who was never granted
// anything.
func TestStorageSharing(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	storages := NewStorageStore(pool)

	owner := seedUser(t, pool, "storage-owner@example.com")
	athlete := seedUser(t, pool, "storage-athlete@example.com")
	stranger := seedUser(t, pool, "storage-stranger@example.com")

	// The shared list says whose bucket it is, so the owner needs a name to
	// say - seedUser makes an account with none.
	if _, err := pool.Exec(ctx, `UPDATE users SET data = data || '{"name":"Camille","surname":"Roux"}'::jsonb WHERE id = $1`, owner); err != nil {
		t.Fatalf("naming the owner: %v", err)
	}

	conn := models.StorageConnection{
		Type: models.StorageTypeS3, Endpoint: "https://s3.example.com",
		BucketName: "videos", AccessKey: "AK", SecretKey: "SK", Private: true,
	}
	stored, err := storages.Create(ctx, owner, conn)
	if err != nil {
		t.Fatalf("creating the storage: %v", err)
	}
	if !stored.Conn.Private || stored.Conn.BucketName != "videos" {
		t.Fatalf("the connection did not round-trip: %+v", stored.Conn)
	}

	// Creating one grants its owner, or the person who just configured it
	// would not be able to use it.
	if role, err := storages.RoleFor(ctx, stored.ID, owner); err != nil || role != models.StorageRoleOwner {
		t.Fatalf("the owner's role is %q (%v), want owner", role, err)
	}
	if role, err := storages.RoleFor(ctx, stored.ID, stranger); err != nil || role != "" {
		t.Errorf("a stranger's role is %q, want none at all", role)
	}

	// Editing one changes it rather than forking a second.
	conn.BucketName = "clips"
	again, err := storages.Update(ctx, stored.ID, conn)
	if err != nil {
		t.Fatalf("editing: %v", err)
	}
	if again.ID != stored.ID || again.Conn.BucketName != "clips" {
		t.Errorf("editing produced %+v", again)
	}

	// Lending it to an athlete as a writer.
	if err := storages.Grant(ctx, stored.ID, athlete, models.StorageRoleWriter); err != nil {
		t.Fatalf("granting: %v", err)
	}
	role, err := storages.RoleFor(ctx, stored.ID, athlete)
	if err != nil || role != models.StorageRoleWriter {
		t.Fatalf("the athlete's role is %q (%v), want writer", role, err)
	}
	if !models.CanWriteStorage(role) || !models.CanReadStorage(role) {
		t.Error("a writer may not write or read")
	}

	// It shows up as somewhere they may upload to, with the owner's name on
	// it, and after their own storage - which they do not have here.
	available, err := storages.ListFor(ctx, athlete)
	if err != nil {
		t.Fatalf("listing for the athlete: %v", err)
	}
	if len(available) != 1 || available[0].ID != stored.ID || available[0].Role != models.StorageRoleWriter {
		t.Fatalf("the athlete sees %+v, want the shared storage as a writer", available)
	}
	if available[0].OwnerName == "" {
		t.Error("the shared storage does not say whose it is")
	}
	if listed, err := storages.ListFor(ctx, stranger); err != nil || len(listed) != 0 {
		t.Errorf("a stranger sees %d storages, want none", len(listed))
	}

	// Changing the role is a change, not a second grant.
	if err := storages.Grant(ctx, stored.ID, athlete, models.StorageRoleReader); err != nil {
		t.Fatalf("changing the role: %v", err)
	}
	grants, err := storages.ListGrants(ctx, stored.ID)
	if err != nil {
		t.Fatalf("listing the grants: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("%d grants, want the owner and the athlete", len(grants))
	}
	if grants[0].Role != models.StorageRoleOwner {
		t.Errorf("the list starts with %q, want the owner", grants[0].Role)
	}
	if grants[1].Role != models.StorageRoleReader {
		t.Errorf("the athlete is %q, want the role they were changed to", grants[1].Role)
	}
	if models.CanWriteStorage(grants[1].Role) {
		t.Error("a reader may write")
	}

	// Taking it back, and the one grant that may not be taken.
	if err := storages.Revoke(ctx, stored.ID, athlete); err != nil {
		t.Fatalf("revoking: %v", err)
	}
	if role, _ := storages.RoleFor(ctx, stored.ID, athlete); role != "" {
		t.Errorf("the athlete still has %q after being revoked", role)
	}
	if err := storages.Revoke(ctx, stored.ID, owner); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoking the owner's own grant returned %v, want a refusal", err)
	}

	// Deleting takes the access list with it.
	if err := storages.Delete(ctx, stored.ID); err != nil {
		t.Fatalf("deleting: %v", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM storage_acl WHERE storage_id = $1`, stored.ID).Scan(&remaining); err != nil {
		t.Fatalf("counting the grants: %v", err)
	}
	if remaining != 0 {
		t.Errorf("%d grants survive a deleted storage", remaining)
	}
}

// TestStorageTargetsKeepTheirOrder covers the priority order several targets
// hang off: an upload goes to every one of them and the link in the post comes
// from the first, so "which is first" is a stored decision rather than
// whichever row was created first.
func TestStorageTargetsKeepTheirOrder(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	storages := NewStorageStore(pool)
	owner := seedUser(t, pool, "storage-order@example.com")

	bucket := func(name string) models.StorageConnection {
		return models.StorageConnection{
			Type: models.StorageTypeS3, Endpoint: "https://s3.example.com",
			BucketName: name, AccessKey: "AK", SecretKey: "SK",
		}
	}

	first, err := storages.Create(ctx, owner, bucket("one"))
	if err != nil {
		t.Fatalf("creating the first: %v", err)
	}
	second, err := storages.Create(ctx, owner, bucket("two"))
	if err != nil {
		t.Fatalf("creating the second: %v", err)
	}
	third, err := storages.Create(ctx, owner, bucket("three"))
	if err != nil {
		t.Fatalf("creating the third: %v", err)
	}
	t.Cleanup(func() {
		for _, id := range []string{first.ID, second.ID, third.ID} {
			_ = storages.Delete(context.Background(), id)
		}
	})

	// Appended, not inserted: a new target is a fallback for the ones already
	// there, never a silent promotion over them.
	names := func() []string {
		listed, err := storages.ListOwn(ctx, owner)
		if err != nil {
			t.Fatalf("listing: %v", err)
		}
		out := make([]string, 0, len(listed))
		for _, storage := range listed {
			out = append(out, storage.Conn.BucketName)
		}
		return out
	}
	if got := names(); !equalStrings(got, []string{"one", "two", "three"}) {
		t.Fatalf("order is %v, want them in the order they were added", got)
	}

	// Promoting the third one.
	if err := storages.Reorder(ctx, owner, []string{third.ID, first.ID, second.ID}); err != nil {
		t.Fatalf("reordering: %v", err)
	}
	if got := names(); !equalStrings(got, []string{"three", "one", "two"}) {
		t.Errorf("order is %v, want the reordered one", got)
	}

	// A partial list is a promotion, not a truncation: what it names goes
	// first, and everything else keeps its own order behind.
	if err := storages.Reorder(ctx, owner, []string{second.ID}); err != nil {
		t.Fatalf("partial reorder: %v", err)
	}
	if got := names(); !equalStrings(got, []string{"two", "three", "one"}) {
		t.Errorf("order is %v, want the named one first and the rest behind", got)
	}

	// Somebody else's storage in the list is ignored rather than moved.
	stranger := seedUser(t, pool, "storage-order-stranger@example.com")
	theirs, err := storages.Create(ctx, stranger, bucket("not-yours"))
	if err != nil {
		t.Fatalf("creating a stranger's: %v", err)
	}
	t.Cleanup(func() { _ = storages.Delete(context.Background(), theirs.ID) })

	if err := storages.Reorder(ctx, owner, []string{theirs.ID, first.ID}); err != nil {
		t.Fatalf("reorder naming a stranger's storage: %v", err)
	}
	if got := names(); !equalStrings(got, []string{"one", "two", "three"}) {
		t.Errorf("order is %v, want only the caller's own to have moved", got)
	}
	if listed, err := storages.ListOwn(ctx, stranger); err != nil || len(listed) != 1 ||
		listed[0].Conn.BucketName != "not-yours" {
		t.Errorf("the stranger's own list came back as %+v (%v)", listed, err)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
