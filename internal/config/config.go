// Package config loads and validates the process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	envDevelopment = "development"
	minSecretBytes = 32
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

type CricbuzzConfig struct {
	APIKey  string
	APIHost string
}

type Config struct {
	Port        string
	Env         string
	LogLevel    string
	CORSOrigins []string
	// ProxyHops is the number of trusted proxies that append to
	// X-Forwarded-For in front of the server (0 = use the socket address).
	ProxyHops int

	MongoURI string
	DBName   string

	JWTSecret []byte
	OTPSecret []byte

	Mail     MailConfig
	LiveKit  LiveKitConfig
	Cricbuzz CricbuzzConfig

	CloudinaryHost string

	// LiveRoomIdle is how long a live room with no clients stays in memory.
	LiveRoomIdle time.Duration
}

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
		LiveKit: LiveKitConfig{
			URL:       get("LIVEKIT_URL", ""),
			APIKey:    get("LIVEKIT_API_KEY", ""),
			APISecret: get("LIVEKIT_API_SECRET", ""),
		},
		Cricbuzz: CricbuzzConfig{
			APIKey:  get("CRICBUZZ_API_KEY", ""),
			APIHost: get("CRICBUZZ_API_HOST", ""),
		},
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
