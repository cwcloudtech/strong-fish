package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"strong-fish-api/internal/aidownload"
	"strong-fish-api/internal/config"
	"strong-fish-api/internal/contact"
	"strong-fish-api/internal/db"
	"strong-fish-api/internal/devicelink"
	"strong-fish-api/internal/email"
	"strong-fish-api/internal/garmin"
	"strong-fish-api/internal/geo"
	"strong-fish-api/internal/googlehealth"
	"strong-fish-api/internal/handlers"
	"strong-fish-api/internal/metrics"
	"strong-fish-api/internal/middleware"
	"strong-fish-api/internal/models"
	"strong-fish-api/internal/myfitnesspal"
	"strong-fish-api/internal/netdial"
	"strong-fish-api/internal/notify"
	"strong-fish-api/internal/oidc"
	"strong-fish-api/internal/router"
	"strong-fish-api/internal/stance"
	"strong-fish-api/internal/store"
	"strong-fish-api/internal/telemetry"
	"strong-fish-api/internal/utils"
	"strong-fish-api/internal/withings"
	"strong-fish-api/internal/yazio"
)

// shutdownTimeout bounds how long the exporters get to flush what they have
// buffered. A process that will not exit is worse than a few lost spans.
const shutdownTimeout = 5 * time.Second

// shutdown flushes one exporter on the way out, logging rather than failing:
// by this point the process is leaving anyway.
func shutdown(fn func(context.Context) error, what string) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		slog.Error("failed to flush on shutdown", "component", what, "error", err)
	}
}

// mfaIssuer is the "issuer" shown by authenticator apps (Google Authenticator
// and friends) next to an enrolled TOTP entry.
const mfaIssuer = "strong-fish"

func main() {
	netdial.Install() // outgoing calls fall back to IPv4

	cfg := config.Load()
	runtime.GOMAXPROCS(cfg.MaxWorkers)

	ctx := context.Background()

	// Before anything else that logs: Setup installs the process-wide slog
	// default, so every slog call below - including the ones reporting a
	// failure to start - goes through the same sinks.
	tel, err := telemetry.Setup(ctx, telemetry.Config{
		Endpoint: cfg.OTELEndpoint, Proto: cfg.OTELProto, Version: cfg.Version,
	})
	if err != nil {
		slog.Error("failed to configure telemetry", "error", err)
		os.Exit(1)
	}
	defer shutdown(tel.Shutdown, "telemetry")

	pool, err := db.Connect(ctx, cfg.DatabaseURL, cfg.PostgresPoolSize)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	userStore := store.NewUserStore(pool)
	clubStore := store.NewClubStore(pool)
	exerciseStore := store.NewExerciseStore(pool)
	oneRMStore := store.NewOneRMStore(pool)
	programStore := store.NewProgramStore(pool)
	socialStore := store.NewSocialStore(pool)
	webauthnStore := store.NewWebAuthnCredentialStore(pool)
	apiKeyStore := store.NewApiKeyStore(pool)
	eventStore := store.NewEventStore(pool)
	invitationStore := store.NewInvitationStore(pool)
	storageStore := store.NewStorageStore(pool)
	messageStore := store.NewMessageStore(pool)
	deviceLinkStore := store.NewDeviceLinkStore(pool)
	aiStore := store.NewAIStore(pool)
	callbackStore := store.NewCallbackStore(pool)
	sessionStore := store.NewSessionStore(pool)
	auditStore := store.NewAuditStore(pool)

	// The geo enricher turns a bare address into a country/city/network. Always
	// built (ip-api needs no key); the ipinfo fallback uses the optional token.
	// The same function enriches a first-seen visit and tags a Discord notice.
	enricher := geo.New(cfg.IpinfoToken).Enrich

	// Discord and Slack notifications for the API's own events (sign-in/out, finished
	// sessions, new posts). Left nil when no webhook is configured, which the
	// handlers treat as "don't announce".
	var notifier handlers.Notifier
	if w := notify.New(cfg.DiscordToken, cfg.SlackToken, enricher); w != nil {
		notifier = w
	}

	// Raise a Discord [ERROR] alert on every 5xx response, best-effort and async so
	// it never blocks the request. Nil (disabled) when no webhook is configured.
	var onServerError middleware.ErrorFunc
	if notifier != nil {
		onServerError = func(method, route string, status int, cid, detail string) {
			if detail == "" {
				detail = "(no detail)"
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				notifier.NotifyText(ctx, fmt.Sprintf("[ERROR] :fire: %d on %s %s, cid = %s : %s",
					status, method, route, cid, detail))
			}()
		}
	}

	// Alert (deduped per subject) when a banned IP or banned user keeps trying to
	// reach the API — the "[BAN] :rotating_light:" notice the ban guards raise.
	var banAlerter *middleware.BanAlerter
	if notifier != nil {
		banAlerter = middleware.NewBanAlerter(func(ctx context.Context, text string) {
			notifier.NotifyText(ctx, text)
		})
	}

	mailer := email.NewSender(cfg.CWCloudAPIURL, cfg.CWCloudAPIKey, cfg.EmailFrom, cfg.APIBaseURL)
	contactClient := contact.New(cfg.CWCloudAPIURL, cfg.CWCloudContactFormID)

	// WebAuthn binds credentials to a relying-party id, which must be the
	// frontend's bare hostname - a security key registered against one origin
	// won't assert against another.
	rpID := cfg.UIBaseURL
	if u, err := url.Parse(cfg.UIBaseURL); err == nil && utils.IsNotBlank(u.Hostname()) {
		rpID = u.Hostname()
	}
	waInstance, err := webauthn.New(&webauthn.Config{
		RPID:          rpID,
		RPDisplayName: mfaIssuer,
		RPOrigins:     []string{cfg.UIBaseURL},
	})
	if err != nil {
		slog.Error("failed to configure WebAuthn", "error", err)
		os.Exit(1)
	}

	providers := oidc.BuildProviders(cfg)

	// The integrations that read what a member's watch counted. One today;
	// the list is what makes adding the next one a line here. Registered even
	// without credentials: the profile screen then shows it as switched off,
	// which is a better answer than an empty space.
	var devices []devicelink.Provider
	googleHealth := googlehealth.New(googlehealth.Config{
		// The same OAuth client that signs people in with Google. One client
		// can ask for different scopes per request, and a second set of
		// credentials for the same Cloud project would only be one more thing
		// to keep in step.
		ClientID:     cfg.OIDCGoogleClientID,
		ClientSecret: cfg.OIDCGoogleClientSecret,
		AuthURL:      cfg.GoogleHealthAuthURL,
		TokenURL:     cfg.GoogleHealthTokenURL,
		APIBaseURL:   cfg.GoogleHealthAPIURL,
	})
	devices = append(devices, googleHealth)
	// After Google Health on purpose: the order is the priority for steps and
	// heart rate (see devicelink.ActivitySource), and a member with both
	// connected is shown their watch's numbers rather than the scale app's.
	devices = append(devices, withings.New(withings.Config{
		ClientID:     cfg.WithingsClientID,
		ClientSecret: cfg.WithingsClientSecret,
		AuthURL:      cfg.WithingsAuthURL,
		APIBaseURL:   cfg.WithingsAPIURL,
	}))
	// Garmin Connect, third in the activity order: a member with Google Health
	// or Withings connected keeps those for steps and heart rate, and Garmin
	// fills in only when neither of the others is there.
	devices = append(devices, garmin.New(garmin.Config{
		TokenURL:   cfg.GarminTokenURL,
		APIBaseURL: cfg.GarminAPIURL,
	}))
	// Stance Fitness: barbell velocity and the RPE it computes from it. Last,
	// since it has no steps or heart rate - it never wins the activity source
	// - and like the others it is registered even unconfigured, so the screen
	// shows it switched off rather than hiding it.
	devices = append(devices, stance.NewProvider(stance.New(stance.Config{
		FirebaseAPIKey:     cfg.StanceFirebaseAPIKey,
		GoogleClientID:     cfg.StanceGoogleClientID,
		SupabaseProjectRef: cfg.StanceSupabaseProjectRef,
		SupabaseAnonKey:    cfg.StanceSupabaseAnonKey,
		SessionsRPC:        cfg.StanceSessionsRPC,
	})))
	// Nutrition sources: a member's food diary, read for the energy and protein
	// they logged. Each is connected per member with their own account - Yazio
	// with an email and password, MyFitnessPal with a personal token - so both
	// need no operator credentials and are always offered. Yazio first, which is
	// the priority when a member somehow connects both.
	devices = append(devices, yazio.New(yazio.Config{}))
	devices = append(devices, myfitnesspal.New(myfitnesspal.Config{}))

	strengthHandler := handlers.NewStrengthHandler(exerciseStore, userStore)
	profileHandler := handlers.NewProfileHandler(userStore, socialStore, clubStore, oneRMStore).
		WithStrength(strengthHandler)

	programHandler := handlers.NewProgramHandler(programStore, clubStore, exerciseStore, oneRMStore,
		userStore, mailer, cfg.MaxUploadSize, cfg.PlateIncrement, cfg.UIBaseURL).
		WithNotify(notifier)

	observability, err := metrics.Setup(ctx, metrics.Config{
		Endpoint: cfg.OTELEndpoint, Proto: cfg.OTELProto, Version: cfg.Version,
	}, userStore, clubStore, programStore)
	if err != nil {
		slog.Error("failed to configure metrics", "error", err)
		os.Exit(1)
	}
	defer shutdown(observability.Shutdown, "metrics")

	// Short-lived store for the files the assistant generates (a member's fitness
	// data, or a training session, as PDF/PNG), swept on a TTL. The link is an
	// unguessable capability in the path, so it works clicked straight from the chat.
	aiDownloadStore := aidownload.New(cfg.AIDownloadDir, cfg.AIDownloadTTL, cfg.AIDownloadSweep,
		cfg.AIDownloadMaxBytes, cfg.APIBaseURL, tel.Logger)
	// SF_AI_DOWNLOAD_STORAGE=s3: the files go to a bucket so any replica serves a
	// link another one created; the disk stays the read fallback and is still swept.
	if cfg.AIDownloadStorage == "s3" {
		s3 := &aidownload.S3{
			Endpoint:  cfg.AIDownloadS3.Endpoint,
			Region:    cfg.AIDownloadS3.Region,
			Bucket:    cfg.AIDownloadS3.Bucket,
			AccessKey: cfg.AIDownloadS3.AccessKey,
			SecretKey: cfg.AIDownloadS3.SecretKey,
			Prefix:    cfg.AIDownloadS3.Prefix,
			PathStyle: cfg.AIDownloadS3.PathStyle,
		}
		if s3.Configured() {
			aiDownloadStore.WithRemote(s3)
			slog.Info("ai downloads stored in S3", "bucket", s3.Bucket, "prefix", s3.Prefix)
		} else {
			slog.Warn("SF_AI_DOWNLOAD_STORAGE=s3 but SF_AI_DOWNLOAD_S3_BUCKET/ACCESS_KEY/SECRET_KEY are not all set; ai downloads stay on disk")
		}
	}
	go aiDownloadStore.StartSweeper(ctx)

	aiHandler := handlers.NewAIHandler(aiStore, userStore, auditStore, cfg.UIBaseURL).
		WithMemberContext(oneRMStore, programStore, programHandler).
		// The assistant's tool calls this very API over loopback, as the member,
		// so it never leaves the host or meets the corporate proxy.
		WithLoopback("http://127.0.0.1:"+cfg.Port).
		// So an export the assistant generates comes back as a temporary download link.
		WithDownloads(aiDownloadStore).
		// Its tool calls authenticate with a short-lived ai-agent-* key minted per
		// prompt and deleted after the answer - never the member's own credential.
		WithToolKeys(apiKeyStore, cfg.AIToolKeyTTL).
		// Labels the built-in MCP server's serverInfo (POST /v1/ai/mcp).
		WithVersion(cfg.Version).
		// The prompt to paste in any chat, with its own 24-hour key.
		WithExternalPrompt(apiKeyStore, cfg.APIBaseURL).
		// Failed connection tests and saves go to Discord (secrets masked).
		WithNotify(notifier)
	// The two know each other: the device screens ask the model for a reading
	// of the last ninety days, and the chat is told what the last day looked
	// like. Wired here rather than in a constructor, because neither can be
	// built with the other already in hand.
	deviceHandler := handlers.NewDeviceHandler(devices, deviceLinkStore, userStore, cfg.JWTSecret,
		cfg.APIBaseURL, cfg.UIBaseURL, aiHandler).
		// So a coach or nutritionist of a shared club - and a public visitor when
		// the member opted in - can read an athlete's health data on their profile.
		WithRelations(profileHandler.RelationTo)
	aiHandler.WithHealth(deviceHandler.FitnessContext)
	aiHandler.WithSleep(deviceHandler.SleepContext)

	api := router.New(router.Handlers{
		User: handlers.NewUserHandler(userStore, webauthnStore, cfg.JWTSecret, cfg.MaxImageSize,
			cfg.ActivationMode, mailer, cfg.APIBaseURL, cfg.UIBaseURL, cfg.ConfirmationEmailTTL).
			WithVisits(sessionStore, enricher, notifier).WithAudit(auditStore),
		MFA: handlers.NewMFAHandler(userStore, webauthnStore, cfg.JWTSecret, cfg.ActivationMode, waInstance, mfaIssuer).
			WithVisits(sessionStore, enricher, notifier, cfg.UIBaseURL).WithAudit(auditStore),
		OIDC: handlers.NewOIDCHandler(providers, userStore, webauthnStore, cfg.JWTSecret,
			cfg.APIBaseURL, cfg.UIBaseURL, cfg.OIDCKeycloakGroups, cfg.ActivationMode).
			WithVisits(sessionStore, enricher, notifier).WithAudit(auditStore),
		Club:     handlers.NewClubHandler(clubStore, userStore, mailer, cfg.MaxImageSize, cfg.UIBaseURL).WithNotify(notifier),
		Exercise: handlers.NewExerciseHandler(exerciseStore, oneRMStore, userStore),
		Program:  programHandler,
		Training: handlers.NewTrainingHandler(programStore, clubStore, userStore, programHandler, aiStore, aiHandler).
			WithNotify(notifier),
		Social: handlers.NewSocialHandler(socialStore, clubStore, userStore, oneRMStore,
			messageStore, cfg.MaxImageSize).WithNotify(notifier),
		Profile: profileHandler,
		Admin: handlers.NewAdminHandler(userStore, webauthnStore, socialStore, sessionStore, auditStore, mailer,
			cfg.ActivationMode, cfg.UIBaseURL).WithNotify(notifier),
		Config: handlers.NewConfigHandler(oidc.Names(providers), cfg.ActivationMode,
			cfg.PlateIncrement, cfg.MaxImageSize, cfg.MaxVideoSize, cfg.MaxAudioSize,
			cfg.Version, contactClient.Configured(),
			cfg.APIBaseURL, cfg.UIBaseURL, cfg.MobileURLPattern, cfg.AboutURL, cfg.DocURL).
			WithCWCloudConsoleURL(cfg.CWCloudConsoleURL),
		Contact: handlers.NewContactHandler(contactClient).WithNotifier(notifier),
		ApiKey:  handlers.NewApiKeyHandler(apiKeyStore),
		// The JWT secret signs the playback links too: both say "this app
		// issued this, and it is still valid", and a deployment that has one
		// has the other.
		Media: handlers.NewMediaHandler(userStore, storageStore, profileHandler,
			cfg.MaxVideoSize, cfg.MaxAudioSize, cfg.APIBaseURL, cfg.JWTSecret),
		Storage:    handlers.NewStorageHandler(storageStore, userStore, cfg.MaxVideoSize),
		Event:      handlers.NewEventHandler(eventStore, clubStore, userStore, cfg.MaxUploadSize),
		Calendar:   handlers.NewCalendarHandler(userStore, eventStore, clubStore, cfg.APIBaseURL),
		Search:     handlers.NewSearchHandler(userStore, clubStore, profileHandler),
		Strength:   strengthHandler,
		AI:         aiHandler,
		AIDownload: handlers.NewAIDownloadHandler(aiDownloadStore),
		Device:     deviceHandler,
		BarSpeed: handlers.NewBarSpeedHandler(store.NewBarSpeedStore(pool)).
			WithTracker(deviceHandler.BarSpeedSets).
			WithSessionSets(func(r *http.Request, userID string) []models.BarSet {
				sets, err := programStore.SessionBarSets(r.Context(), userID)
				if err != nil {
					return nil
				}
				return sets
			}),
		Callback: handlers.NewCallbackHandler(callbackStore),
		Invitation: handlers.NewInvitationHandler(invitationStore, clubStore, userStore,
			mailer, cfg.UIBaseURL),
		Message: handlers.NewMessageHandler(messageStore, userStore, profileHandler, mailer, cfg.MaxImageSize, cfg.UIBaseURL).
			WithNotify(notifier),
	}, userStore, clubStore, router.Options{
		JWTSecret:          cfg.JWTSecret,
		ApiKeys:            apiKeyStore,
		ActivationMode:     cfg.ActivationMode,
		CorsEnabled:        cfg.CorsEnabled,
		CorsAllowedOrigins: cfg.CorsAllowedOrigins,
		ManifestPath:       cfg.ManifestPath,
		Version:            cfg.Version,
		Instrument:         middleware.Instrument(tel.Tracer, tel.Logger, observability.Observe, onServerError),
		MetricsHandler:     observability.Handler,
		Visitors:           sessionStore,
		Enricher:           enricher,
		BanAlerter:         banAlerter,
	})

	// Announce the boot to Discord: a "[START] :rocket:" so the channel shows a
	// deploy went through and which version is now up. Best-effort and async so
	// it never holds up the listen. Nil (disabled) without a webhook.
	if notifier != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			notifier.NotifyText(ctx, fmt.Sprintf("[START] :rocket: the strong-fish API is up, version %s", cfg.Version))
		}()
	}

	slog.Info("strong-fish api listening", "port", cfg.Port, "version", cfg.Version,
		"activationMode", cfg.ActivationMode, "oidcProviders", oidc.Names(providers),
		"contactForm", contactClient.Configured(), "otelEndpoint", cfg.OTELEndpoint)

	if err := http.ListenAndServe(":"+cfg.Port, api); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}
