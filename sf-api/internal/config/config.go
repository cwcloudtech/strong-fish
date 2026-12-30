package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"strong-fish-api/internal/models"
	"strong-fish-api/internal/utils"
)

type Config struct {
	Port                     string
	DatabaseURL              string
	JWTSecret                string
	MaxWorkers               int
	PostgresPoolSize         int
	CorsEnabled              bool
	CorsAllowedOrigins       []string
	Version                  string
	ManifestPath             string
	MaxImageSize             int64
	MaxUploadSize            int64
	PlateIncrement           float64
	APIBaseURL               string
	UIBaseURL                string
	OIDCGoogleClientID       string
	OIDCGoogleClientSecret   string
	OIDCGithubClientID       string
	OIDCGithubClientSecret   string
	OIDCKeycloakBaseURL      string
	OIDCKeycloakClientID     string
	OIDCKeycloakClientSecret string
	OIDCKeycloakGroups       []string
	// The Google Health integration - where a member's steps come from now
	// that the Fitbit Web API is switched off - reuses the Google OIDC client
	// above rather than asking for a second one. It is the same Google Cloud
	// project either way, and one OAuth client can ask for different scopes
	// per request: signing in asks for an identity, connecting a watch asks to
	// read activity.
	//
	// These three URLs are overridable so the flow can be pointed somewhere
	// else while developing; left blank they are Google's own.
	GoogleHealthAuthURL  string
	GoogleHealthTokenURL string
	GoogleHealthAPIURL   string
	// Withings - body composition from its scales, and steps and heart rate
	// from its watches - has its own OAuth client, created in the Withings
	// developer dashboard. The two URLs are only for development.
	WithingsClientID     string
	WithingsClientSecret string
	WithingsAuthURL      string
	WithingsAPIURL       string
	// Garmin Connect Personal API - steps, heart rate and body composition, the
	// third activity source. Each member enters their own personal API key (no
	// OAuth, no operator key); these only override Garmin's default endpoints.
	GarminTokenURL string
	GarminAPIURL   string
	// Stance Fitness - barbell-velocity sets and the velocity-derived RPE. All
	// of these are provided by Stance (hello@stancefitness.co). Identity is
	// Firebase Auth; the sets are read from Supabase with the anon key. The
	// Firebase API key, the Supabase project ref and the anon key together
	// switch the feature on; any of them empty leaves it off.
	StanceFirebaseAPIKey     string
	StanceSupabaseProjectRef string
	StanceSupabaseAnonKey    string
	// StanceGoogleClientID is the project's public Google client id (the app's
	// default_web_client_id). The client uses it to obtain a Google ID token;
	// no secret is involved. Empty leaves only email/password pairing.
	StanceGoogleClientID string
	// StanceSessionsRPC overrides the sessions RPC the sets are read through
	// (keyed by the member's Firebase uid); blank uses Stance's default.
	StanceSessionsRPC    string
	CWCloudAPIURL        string
	CWCloudAPIKey        string
	CWCloudContactFormID string
	EmailFrom            string
	ConfirmationEmailTTL time.Duration
	ActivationMode       string
	MobileURLPattern     string
	MaxVideoSize         int64
	MaxAudioSize         int64
	// AIDownloadDir is where the assistant's generated exports (a member's
	// fitness/health data or a training session, as PDF/PNG) are written, one
	// random sub-folder per file; AIDownloadTTL is how long each file and its
	// download link stay usable before the sweeper removes it; AIDownloadMaxBytes
	// caps one file; AIDownloadSweep is how often the purge job runs.
	AIDownloadDir      string
	AIDownloadTTL      time.Duration
	AIDownloadMaxBytes int64
	AIDownloadSweep    time.Duration
	// AIDownloadStorage is where those files go: "disk" (the default,
	// AIDownloadDir) or "s3" - an S3-compatible bucket, so several API replicas
	// serve a link another one created. s3 needs AIDownloadS3.Bucket and the
	// keys; without them the API warns and stays on disk.
	AIDownloadStorage string
	AIDownloadS3      AIDownloadS3Config
	// AIToolKeyTTL is how long the assistant's per-prompt ai-agent-* API key
	// lives if it is not deleted when the answer is done
	// (SF_AI_TOOL_KEY_TTL_HOURS, default 2).
	AIToolKeyTTL time.Duration
	// OTELEndpoint is the single collector traces, logs and metrics are all
	// pushed to. Blank disables export - logs still go to stdout/stderr, and
	// /v1/metrics still serves, so a deployment with no collector is fully
	// observable locally.
	OTELEndpoint string
	OTELProto    string
	// AboutURL is where the About link points. The page itself lives in the
	// wiki now, so the app links out rather than shipping a second copy of the
	// text that would drift from it.
	AboutURL string
	// DocURL is the wiki's own root, linked from the sidebar.
	DocURL string
	// CWCloudConsoleURL is the CWCloud console's root. The AI subscriptions
	// screens link to its /signup page ("Create a CWCloud account") so a
	// member without a CWCloud key is one click from getting one.
	CWCloudConsoleURL string
	// IpinfoToken is the optional ipinfo.io API token the geo enricher uses as
	// its fallback provider; ip-api (tried first) needs none, so this is blank
	// in most deployments.
	IpinfoToken string
	// DiscordToken is the incoming-webhook token the API posts its own event
	// notifications to (sign-in/out, finished sessions, new posts). Blank or
	// "changeit" disables them. Mapped from the runner's DISCORD_TOKEN_PUBLIC in
	// ci/app/compute-env.sh - the same webhook the deploy notice uses.
	DiscordToken string
	// SlackToken is the T.../B.../... of a Slack incoming webhook, independent of
	// Discord: with both, each notice goes to both. Same way to disable it.
	SlackToken string
}

const (
	// defaultMaxImageSize caps a single base64 image (avatar, club logo, post
	// picture) - they're stored inline in the JSONB payload, so this is also
	// what keeps a row from growing unbounded.
	defaultMaxImageSize int64 = 2 * 1024 * 1024
	// defaultMaxUploadSize caps an uploaded program spreadsheet.
	defaultMaxUploadSize int64 = 10 * 1024 * 1024
	// defaultConfirmationEmailExpirationHours bounds how long an
	// account-confirmation or password-reset link stays usable.
	defaultConfirmationEmailExpirationHours = 24
	// defaultMaxVideoSize caps one uploaded video. Unlike images, videos never
	// touch this app's own storage - they go to the member's own bucket - so
	// this is about what is reasonable to push through the API, not about what
	// a row can hold.
	//
	// 500MB, sized to two minutes of a phone's video, which is the length of a
	// warm-up set filmed from the side: a minute of 1080p30 runs 60-75MB and
	// 1080p60 twice that, so two minutes wants 300MB before anybody has
	// touched the camera settings. The earlier 20MB stopped at eight seconds
	// and did it *mid-transfer*, which reads on a phone as a lost connection
	// rather than as a limit. Deployments that pay for the bandwidth can lower
	// it with SF_MAX_VIDEO_SIZE.
	defaultMaxVideoSize int64 = 500 * 1024 * 1024
	// defaultMaxAudioSize caps one voice message. Far below the video cap: a
	// spoken message is a fraction of the size, and sharing the video budget
	// would only invite a recording nobody wants to wait for.
	defaultMaxAudioSize int64 = 25 * 1024 * 1024
	// defaultPlateIncrement is the weight step computed loads are rounded to
	// for the "on the bar" column: 2.5kg is one small plate per side.
	defaultPlateIncrement = 2.5
)

// AIDownloadS3Config is the bucket the AI downloads go to with
// SF_AI_DOWNLOAD_STORAGE=s3 (dedicated SF_AI_DOWNLOAD_S3_* variables, not shared
// with the storage connections). An empty Endpoint means AWS for Region.
type AIDownloadS3Config struct {
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	Prefix    string
	PathStyle bool
}

func Load() Config {
	user := os.Getenv("POSTGRES_USER")
	pass := os.Getenv("POSTGRES_PASSWORD")
	host := os.Getenv("POSTGRES_HOST")
	port := utils.GetEnv("POSTGRES_PORT", "5432")
	database := os.Getenv("POSTGRES_DB")
	sslmode := utils.GetEnv("POSTGRES_SSLMODE", "disable")

	maxWorkers, err := strconv.Atoi(utils.GetEnv("MAX_WORKERS", "5"))
	if err != nil || maxWorkers <= 0 {
		maxWorkers = 5
	}

	postgresPoolSize, err := strconv.Atoi(utils.GetEnv("POSTGRES_POOL_SIZE", "5"))
	if err != nil || postgresPoolSize <= 0 {
		postgresPoolSize = 5
	}

	maxImageSize, err := strconv.ParseInt(os.Getenv("SF_MAX_IMAGE_SIZE"), 10, 64)
	if err != nil || maxImageSize <= 0 {
		maxImageSize = defaultMaxImageSize
	}

	maxUploadSize, err := strconv.ParseInt(os.Getenv("SF_MAX_UPLOAD_SIZE"), 10, 64)
	if err != nil || maxUploadSize <= 0 {
		maxUploadSize = defaultMaxUploadSize
	}

	// A negative increment would round loads backwards; zero is meaningful
	// though - it disables rounding for gyms with fractional plates.
	plateIncrement, err := strconv.ParseFloat(os.Getenv("SF_PLATE_INCREMENT"), 64)
	if err != nil || plateIncrement < 0 {
		plateIncrement = defaultPlateIncrement
	}

	maxVideoSize, err := strconv.ParseInt(os.Getenv("SF_MAX_VIDEO_SIZE"), 10, 64)
	if err != nil || maxVideoSize <= 0 {
		maxVideoSize = defaultMaxVideoSize
	}

	maxAudioSize, err := strconv.ParseInt(os.Getenv("SF_MAX_AUDIO_SIZE"), 10, 64)
	if err != nil || maxAudioSize <= 0 {
		maxAudioSize = defaultMaxAudioSize
	}

	confirmationHours, err := strconv.Atoi(os.Getenv("SF_CONFIRMATION_EMAIL_EXPIRATION"))
	if err != nil || confirmationHours <= 0 {
		confirmationHours = defaultConfirmationEmailExpirationHours
	}

	// Anyone can subscribe, so email confirmation is the default: a new
	// account activates itself through its link rather than waiting on a
	// superadmin.
	activationMode := utils.GetEnv("SF_ACTIVATION_MODE", models.ActivationModeEmail)
	if !models.IsValidActivationMode(activationMode) {
		activationMode = models.ActivationModeEmail
	}

	// The assistant's generated exports are short-lived: kept only long enough
	// for the member to click the link the agent posts.
	aiDownloadMaxBytes, err := strconv.ParseInt(os.Getenv("SF_AI_DOWNLOAD_MAX_BYTES"), 10, 64)
	if err != nil || aiDownloadMaxBytes <= 0 {
		aiDownloadMaxBytes = 25 * 1024 * 1024
	}
	aiDownloadTTL := 30 * time.Minute
	if m, err := strconv.Atoi(os.Getenv("SF_AI_DOWNLOAD_TTL_MINUTES")); err == nil && m > 0 {
		aiDownloadTTL = time.Duration(m) * time.Minute
	}
	aiDownloadSweep := 5 * time.Minute
	if m, err := strconv.Atoi(os.Getenv("SF_AI_DOWNLOAD_SWEEP_MINUTES")); err == nil && m > 0 {
		aiDownloadSweep = time.Duration(m) * time.Minute
	}
	aiToolKeyTTL := 2 * time.Hour
	if hours, err := strconv.Atoi(utils.GetEnv("SF_AI_TOOL_KEY_TTL_HOURS", "2")); err == nil && hours > 0 {
		aiToolKeyTTL = time.Duration(hours) * time.Hour
	}

	return Config{
		Port:                     utils.GetEnv("PORT", "8080"),
		DatabaseURL:              fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=%s", user, pass, host, port, database, sslmode),
		JWTSecret:                os.Getenv("JWT_SECRET"),
		MaxWorkers:               maxWorkers,
		PostgresPoolSize:         postgresPoolSize,
		CorsEnabled:              utils.IsTrue(os.Getenv("SF_CORS_ENABLED")),
		CorsAllowedOrigins:       utils.SplitList(utils.GetEnv("SF_CORS_ALLOWED_ORIGINS", "*")),
		Version:                  versionFromManifest(utils.GetEnv("SF_MANIFEST_PATH", "manifest.json"), utils.GetEnv("APP_VERSION", "1.0.0")),
		ManifestPath:             utils.GetEnv("SF_MANIFEST_PATH", "manifest.json"),
		MaxImageSize:             maxImageSize,
		MaxUploadSize:            maxUploadSize,
		PlateIncrement:           plateIncrement,
		APIBaseURL:               utils.GetBaseUrlFromEnvWithFallback("SF_API_URL", "http://localhost:8080"),
		UIBaseURL:                utils.GetBaseUrlFromEnvWithFallback("SF_UI_URL", "http://localhost:3000"),
		OIDCGoogleClientID:       os.Getenv("SF_OIDC_GOOGLE_CLIENT_ID"),
		OIDCGoogleClientSecret:   os.Getenv("SF_OIDC_GOOGLE_CLIENT_SECRET"),
		OIDCGithubClientID:       os.Getenv("SF_OIDC_GITHUB_CLIENT_ID"),
		OIDCGithubClientSecret:   os.Getenv("SF_OIDC_GITHUB_CLIENT_SECRET"),
		OIDCKeycloakBaseURL:      utils.GetBaseUrlFromEnv("SF_OIDC_KEYCLOAK_BASE_URL"),
		OIDCKeycloakClientID:     os.Getenv("SF_OIDC_KEYCLOAK_CLIENT_ID"),
		OIDCKeycloakClientSecret: os.Getenv("SF_OIDC_KEYCLOAK_CLIENT_SECRET"),
		OIDCKeycloakGroups:       utils.SplitList(os.Getenv("SF_OIDC_KEYCLOAK_GROUPS")),
		GoogleHealthAuthURL:      os.Getenv("SF_GOOGLE_HEALTH_AUTH_URL"),
		GoogleHealthTokenURL:     os.Getenv("SF_GOOGLE_HEALTH_TOKEN_URL"),
		GoogleHealthAPIURL:       os.Getenv("SF_GOOGLE_HEALTH_API_URL"),
		WithingsClientID:         os.Getenv("SF_WITHINGS_CLIENT_ID"),
		WithingsClientSecret:     os.Getenv("SF_WITHINGS_CLIENT_SECRET"),
		WithingsAuthURL:          os.Getenv("SF_WITHINGS_AUTH_URL"),
		WithingsAPIURL:           os.Getenv("SF_WITHINGS_API_URL"),
		GarminTokenURL:           os.Getenv("SF_GARMIN_TOKEN_URL"),
		GarminAPIURL:             os.Getenv("SF_GARMIN_API_URL"),
		StanceFirebaseAPIKey:     os.Getenv("SF_STANCE_FIREBASE_API_KEY"),
		StanceSupabaseProjectRef: os.Getenv("SF_STANCE_SUPABASE_PROJECT_REF"),
		StanceSupabaseAnonKey:    os.Getenv("SF_STANCE_SUPABASE_ANON_KEY"),
		StanceGoogleClientID:     os.Getenv("SF_STANCE_GOOGLE_CLIENT_ID"),
		StanceSessionsRPC:        os.Getenv("SF_STANCE_SESSIONS_RPC"),
		CWCloudAPIURL:            utils.GetBaseUrlFromEnvWithFallback("CWCLOUD_API_URL", "https://api.cwcloud.tech"),
		CWCloudAPIKey:            os.Getenv("CWCLOUD_API_KEY"),
		CWCloudContactFormID:     os.Getenv("CWCLOUD_CONTACT_FORM_ID"),
		EmailFrom:                utils.GetEnv("SF_MAIL_FROM", "noreply@cwcloud.tech"),
		ConfirmationEmailTTL:     time.Duration(confirmationHours) * time.Hour,
		ActivationMode:           activationMode,
		MobileURLPattern:         utils.GetEnv("SF_MOBILE_URL_PATTERN", "/strong-fish-v{version}.apk"),
		MaxVideoSize:             maxVideoSize,
		MaxAudioSize:             maxAudioSize,
		AIDownloadDir:            utils.GetEnv("SF_AI_DOWNLOAD_DIR", "storage"),
		AIDownloadTTL:            aiDownloadTTL,
		AIDownloadMaxBytes:       aiDownloadMaxBytes,
		AIDownloadSweep:          aiDownloadSweep,
		AIDownloadStorage:        strings.ToLower(strings.TrimSpace(utils.GetEnv("SF_AI_DOWNLOAD_STORAGE", "disk"))),
		AIDownloadS3: AIDownloadS3Config{
			Endpoint:  utils.GetEnv("SF_AI_DOWNLOAD_S3_ENDPOINT", ""),
			Region:    utils.GetEnv("SF_AI_DOWNLOAD_S3_REGION", "us-east-1"),
			Bucket:    utils.GetEnv("SF_AI_DOWNLOAD_S3_BUCKET", ""),
			AccessKey: utils.GetEnv("SF_AI_DOWNLOAD_S3_ACCESS_KEY", ""),
			SecretKey: utils.GetEnv("SF_AI_DOWNLOAD_S3_SECRET_KEY", ""),
			Prefix:    utils.GetEnv("SF_AI_DOWNLOAD_S3_PREFIX", "strongfish/ai-downloads/"),
			PathStyle: utils.IsTrue(utils.GetEnv("SF_AI_DOWNLOAD_S3_PATH_STYLE", "false")),
		},
		AIToolKeyTTL: aiToolKeyTTL,
		OTELEndpoint: os.Getenv("SF_OTEL_ENDPOINT"),
		OTELProto:    utils.GetEnv("SF_OTEL_PROTO", "otlp/grpc"),
		AboutURL:     utils.GetEnv("SF_ABOUT_URL", "https://doc.strong-fish.com/docs/about"),
		DocURL:       utils.GetEnv("SF_DOC_URL", "https://doc.strong-fish.com"),
		CWCloudConsoleURL: strings.TrimRight(
			utils.GetEnv("SF_CWCLOUD_CONSOLE_URL", "https://console.cwcloud.tech"), "/"),
		IpinfoToken:  os.Getenv("SF_IPINFO_TOKEN"),
		DiscordToken: os.Getenv("DISCORD_TOKEN"),
		SlackToken:   os.Getenv("SLACK_TOKEN"),
	}
}

// versionFromManifest reads the version field from the manifest JSON file at
// path, falling back to fallback if the file can't be read or parsed.
func versionFromManifest(path, fallback string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &m); err != nil || utils.IsBlank(m.Version) {
		return fallback
	}
	return m.Version
}
