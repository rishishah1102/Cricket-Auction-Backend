// Package config loads and validates the process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	envDevelopment = "development"
	minSecretBytes = 32

	defaultCricbuzzHost = "crickbuzz-official-apis.p.rapidapi.com"
	defaultLeaseSeconds = 60

	defaultLiveKitMinutes = 5000
)

type MailConfig struct {
	Provider    string // brevo | smtp | log
	BrevoAPIKey string
	From        string
	FromName    string
	SMTPHost    string
	SMTPPort    int
	SMTPUser    string
	SMTPPass    string
}

type LiveKitConfig struct {
	URL       string
	APIKey    string
	APISecret string
}

// Configured reports whether the project's three keys are set.
func (l LiveKitConfig) Configured() bool { return l.URL != "" && l.APIKey != "" && l.APISecret != "" }

type CricbuzzConfig struct {
	APIKey  string
	APIHost string // defaults to defaultCricbuzzHost
	// MonthlyQuota caps Cricbuzz requests per UTC month (1..100000).
	MonthlyQuota int
	// FixtureDir serves recorded responses instead of calling RapidAPI (development only).
	FixtureDir string
	// FixtureDelay slows each fixture read (development only).
	FixtureDelay time.Duration
}

// Enabled reports whether the Cricbuzz client can serve requests.
func (c CricbuzzConfig) Enabled() bool { return c.APIKey != "" || c.FixtureDir != "" }

type SeasonConfig struct {
	// CronSecret guards the external cron endpoint; empty disables it.
	CronSecret []byte
	// SyncEvery is the in-process sync ticker period; 0 disables it.
	SyncEvery time.Duration
	// LeaseTTL is how long a fixture sync lease lasts.
	LeaseTTL time.Duration
}

type Config struct {
	Port        string
	Env         string
	LogLevel    string
	CORSOrigins []string
	// AppURL is the web app's address, used for links in emails. APP_URL,
	// else the first CORS origin.
	AppURL string
	// ProxyHops is the number of trusted proxies that append to
	// X-Forwarded-For in front of the server (0 = use the socket address).
	ProxyHops int

	MongoURI string
	DBName   string

	JWTSecret []byte
	OTPSecret []byte

	Mail    MailConfig
	LiveKit LiveKitConfig
	// LiveKitFallback is the optional second project (the _2 keys).
	LiveKitFallback LiveKitConfig
	// LiveKitMonthlyMinutes is the participant-minutes budget per project per month.
	LiveKitMonthlyMinutes int
	Cricbuzz              CricbuzzConfig
	Season                SeasonConfig

	CloudinaryHost string

	// LiveRoomIdle is how long a live room with no clients stays in memory.
	LiveRoomIdle time.Duration
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)

// IsDev reports whether the server runs in development mode.
func (c Config) IsDev() bool { return c.Env == envDevelopment }

// Load reads the configuration through getenv. Every problem is collected
// into one error that names variables, never their values.
func Load(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}

	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	require := func(key string) string {
		v := get(key, "")
		if v == "" {
			bad("%s is required", key)
		}
		return v
	}

	cfg := Config{
		Port:           get("PORT", "8080"),
		Env:            get("APP_ENV", "production"),
		LogLevel:       get("LOG_LEVEL", "info"),
		MongoURI:       require("MONGODB_URI"),
		DBName:         require("DATABASE_NAME"),
		CloudinaryHost: get("CLOUDINARY_HOST", "res.cloudinary.com"),
		Cricbuzz: CricbuzzConfig{
			APIKey:     get("CRICBUZZ_API_KEY", ""),
			APIHost:    get("CRICBUZZ_API_HOST", defaultCricbuzzHost),
			FixtureDir: get("CRICBUZZ_FIXTURE_DIR", ""),
		},
	}

	// Each LiveKit group is all-or-none; the fallback needs the primary.
	livekit := func(suffix string) LiveKitConfig {
		l := LiveKitConfig{
			URL:       get("LIVEKIT_URL"+suffix, ""),
			APIKey:    get("LIVEKIT_API_KEY"+suffix, ""),
			APISecret: get("LIVEKIT_API_SECRET"+suffix, ""),
		}
		set := 0
		for _, v := range [...]string{l.URL, l.APIKey, l.APISecret} {
			if v != "" {
				set++
			}
		}
		if set != 0 && set != 3 {
			bad("LIVEKIT_URL%[1]s, LIVEKIT_API_KEY%[1]s and LIVEKIT_API_SECRET%[1]s must be set together or all left empty", suffix)
		}
		if l.URL != "" && !strings.HasPrefix(l.URL, "wss://") && !strings.HasPrefix(l.URL, "https://") {
			bad("LIVEKIT_URL%s must start with wss:// or https://", suffix)
		}
		return l
	}
	cfg.LiveKit, cfg.LiveKitFallback = livekit(""), livekit("_2")
	if cfg.LiveKitFallback.Configured() && !cfg.LiveKit.Configured() {
		bad("the LIVEKIT_URL_2 group needs the primary LIVEKIT_URL group")
	}
	if n, err := strconv.Atoi(get("LIVEKIT_MONTHLY_MINUTES", strconv.Itoa(defaultLiveKitMinutes))); err != nil || n < 1 || n > 10000000 {
		bad("LIVEKIT_MONTHLY_MINUTES must be a number from 1 to 10000000")
	} else {
		cfg.LiveKitMonthlyMinutes = n
	}

	if q, err := strconv.Atoi(get("CRICBUZZ_MONTHLY_QUOTA", "90")); err != nil || q < 1 || q > 100000 {
		bad("CRICBUZZ_MONTHLY_QUOTA must be a number from 1 to 100000")
	} else {
		cfg.Cricbuzz.MonthlyQuota = q
	}
	if !hostRe.MatchString(cfg.Cricbuzz.APIHost) {
		bad("CRICBUZZ_API_HOST must be a bare host name")
	}
	if cfg.Cricbuzz.FixtureDir != "" && cfg.Env != envDevelopment {
		bad("CRICBUZZ_FIXTURE_DIR is allowed only when APP_ENV=development")
	}
	if ms, err := strconv.Atoi(get("CRICBUZZ_FIXTURE_DELAY_MS", "0")); err != nil || ms < 0 || ms > 60000 {
		bad("CRICBUZZ_FIXTURE_DELAY_MS must be a number from 0 to 60000")
	} else if ms > 0 && cfg.Env != envDevelopment {
		bad("CRICBUZZ_FIXTURE_DELAY_MS is allowed only when APP_ENV=development")
	} else {
		cfg.Cricbuzz.FixtureDelay = time.Duration(ms) * time.Millisecond
	}

	if v := getenv("SEASON_CRON_SECRET"); v != "" {
		if len(v) < minSecretBytes {
			bad("SEASON_CRON_SECRET must be empty or at least %d bytes", minSecretBytes)
		}
		cfg.Season.CronSecret = []byte(v)
	}
	if mins, err := strconv.Atoi(get("SEASON_SYNC_EVERY_MINUTES", "30")); err != nil || (mins != 0 && (mins < 5 || mins > 1440)) {
		bad("SEASON_SYNC_EVERY_MINUTES must be 0 or a number from 5 to 1440")
	} else {
		cfg.Season.SyncEvery = time.Duration(mins) * time.Minute
	}
	if secs, err := strconv.Atoi(get("SEASON_LEASE_SECONDS", strconv.Itoa(defaultLeaseSeconds))); err != nil || secs < 1 || secs > 3600 {
		bad("SEASON_LEASE_SECONDS must be a number from 1 to 3600")
	} else if secs != defaultLeaseSeconds && cfg.Env != envDevelopment {
		bad("SEASON_LEASE_SECONDS other than %d is allowed only when APP_ENV=development", defaultLeaseSeconds)
	} else {
		cfg.Season.LeaseTTL = time.Duration(secs) * time.Second
	}

	if cfg.CloudinaryHost == "" || strings.ContainsAny(cfg.CloudinaryHost, "/:@ ") {
		bad("CLOUDINARY_HOST must be a bare host name")
	}

	if hops, err := strconv.Atoi(get("TRUST_PROXY_HOPS", "0")); err != nil || hops < 0 || hops > 5 {
		bad("TRUST_PROXY_HOPS must be a number from 0 to 5")
	} else {
		cfg.ProxyHops = hops
	}

	if secs, err := strconv.Atoi(get("LIVE_ROOM_IDLE_SECONDS", "120")); err != nil || secs < 1 || secs > 3600 {
		bad("LIVE_ROOM_IDLE_SECONDS must be a number from 1 to 3600")
	} else {
		cfg.LiveRoomIdle = time.Duration(secs) * time.Second
	}

	for _, o := range strings.Split(get("CORS_ORIGINS", ""), ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.CORSOrigins = append(cfg.CORSOrigins, o)
		}
	}
	cfg.AppURL = strings.TrimRight(get("APP_URL", ""), "/")
	if cfg.AppURL == "" && len(cfg.CORSOrigins) > 0 {
		cfg.AppURL = strings.TrimRight(cfg.CORSOrigins[0], "/")
	}
	if cfg.AppURL != "" && !strings.HasPrefix(cfg.AppURL, "https://") && !strings.HasPrefix(cfg.AppURL, "http://") {
		bad("APP_URL must start with http:// or https://")
	}

	if _, err := strconv.Atoi(cfg.Port); err != nil {
		bad("PORT must be a number")
	}

	secret := func(key string) []byte {
		v := getenv(key)
		if len(v) < minSecretBytes {
			bad("%s must be at least %d bytes", key, minSecretBytes)
		}
		return []byte(v)
	}
	cfg.JWTSecret = secret("JWT_SECRET")
	cfg.OTPSecret = secret("OTP_SECRET")

	m := MailConfig{
		Provider:    strings.ToLower(get("MAIL_PROVIDER", "brevo")),
		BrevoAPIKey: get("BREVO_API_KEY", ""),
		From:        get("MAIL_FROM", ""),
		FromName:    get("MAIL_FROM_NAME", ""),
		SMTPHost:    get("SMTP_HOST", ""),
		SMTPUser:    get("SMTP_USERNAME", ""),
		SMTPPass:    get("SMTP_PASSWORD", ""),
	}
	switch m.Provider {
	case "brevo":
		if m.BrevoAPIKey == "" {
			bad("BREVO_API_KEY is required when MAIL_PROVIDER=brevo")
		}
		if m.From == "" {
			bad("MAIL_FROM is required when MAIL_PROVIDER=brevo")
		}
	case "smtp":
		// Gmail and most SMTP providers only accept the authenticated account as sender.
		if m.From == "" && strings.Contains(m.SMTPUser, "@") {
			m.From = m.SMTPUser
		}
		if m.SMTPHost == "" || m.SMTPUser == "" || m.SMTPPass == "" || m.From == "" {
			bad("SMTP_HOST, SMTP_USERNAME, SMTP_PASSWORD and MAIL_FROM (defaults to SMTP_USERNAME when it is an email) are required when MAIL_PROVIDER=smtp")
		}
		port, err := strconv.Atoi(get("SMTP_PORT", "587"))
		if err != nil {
			bad("SMTP_PORT must be a number")
		}
		m.SMTPPort = port
	case "log":
		if cfg.Env != envDevelopment {
			bad("MAIL_PROVIDER=log is allowed only when APP_ENV=development")
		}
	default:
		bad("MAIL_PROVIDER must be one of brevo, smtp, log")
	}
	cfg.Mail = m

	if len(problems) > 0 {
		return Config{}, errors.New("invalid configuration: " + strings.Join(problems, "; "))
	}
	return cfg, nil
}
