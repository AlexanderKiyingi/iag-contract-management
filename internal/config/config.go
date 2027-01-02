package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-platform-go/corsenv"
)

// Config holds runtime knobs for the contract-management service.
// Post-cutover: no local JWT, no AllowMemoryFallback, no demo reset. Auth is
// the platform authentication service via JWKS + audience.
type Config struct {
	ServiceName     string
	Port            string
	Environment     string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration

	DatabaseURL string

	// Platform auth.
	JWTIssuer string
	JWKSURL   string
	Audience  string

	// Outbound service credentials (for /v1/permissions/register and any
	// future calls to other platform services).
	ServiceClientID     string
	ServiceClientSecret string
	AuthTokenURL        string
	// ChatAPIURL is the iag-chat base (gateway: .../api/v1/chat); empty disables
	// contract discussion threads.
	ChatAPIURL string
	// UpstreamERP is HR (iag-erp), read for its staff list; empty disables the
	// contract manager picker.
	UpstreamERP string

	AllowedOrigins  []string
	RateLimitPerMin int
	MaxBodyBytes    int64

	// TrustedProxies lists upstream proxy IPs/CIDRs that Gin should trust
	// when reading X-Forwarded-For. Set to your gateway/load-balancer.
	// Empty list = trust nobody (ClientIP() falls back to RemoteAddr).
	TrustedProxies []string

	// RedisURL enables cross-instance workspace refreshes. Empty keeps the
	// WebSocket push local to whichever instance served the write, which is
	// complete on one instance and silently partial on more than one.
	RedisURL string

	// RequestTimeout is the per-request deadline applied by the timeout
	// middleware. Zero disables it.
	RequestTimeout time.Duration

	// SeedOnStartup writes the demo workspace into the DB on first run (when
	// the DB is empty). Always false in production — the demo workspace was
	// purged from the platform and re-seeding it would also collide with legacy
	// table shapes (e.g. audit_entries.id BIGINT vs the current schema's TEXT).
	// Elsewhere it defaults to true; set SEED_ON_STARTUP=true|false to override.
	SeedOnStartup bool

	// ApprovalChainsFromDB moves the payment, variation and requisition
	// approval chains onto the platform chain store: versions, a change log,
	// draft then confirm (a second person for money), desks held by group, and
	// the shared admin API. Off by default. APPROVAL_CHAINS_FROM_DB.
	ApprovalChainsFromDB bool

	// RequestsOnPlatform turns on raising and approving general, payment (IPC),
	// oral-payment and equipment / vehicle requests here. Off by default: the ERP
	// monolith approves them and the platform only follows its decisions (clone
	// loader 21). Needs ApprovalChainsFromDB, because the requests walk the
	// stored chains. REQUESTS_ON_PLATFORM.
	RequestsOnPlatform bool

	// S3 is the S3-compatible object store (AWS S3 / Cloudflare R2 / MinIO)
	// used for governance document uploads. Disabled when not fully configured.
	S3 S3Config
}

// S3Config holds S3-compatible object-storage credentials for document uploads.
// The service never proxies file bytes: it issues presigned URLs and the
// browser uploads/downloads directly against the bucket.
type S3Config struct {
	Endpoint  string // host without scheme, e.g. s3.amazonaws.com or <acct>.r2.cloudflarestorage.com
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	UseSSL    bool
}

// Configured reports whether enough is set to issue presigned URLs.
func (s S3Config) Configured() bool {
	return s.Endpoint != "" && s.Bucket != "" && s.AccessKey != "" && s.SecretKey != ""
}

// Load reads configuration from env.
func Load() Config {
	env := strings.ToLower(envStr("ENVIRONMENT", envStr("APP_ENV", "development")))

	issuer := envStr("JWT_ISSUER", "http://localhost:3001")
	jwksURL := envStr("JWKS_URL", strings.TrimRight(issuer, "/")+"/.well-known/jwks.json")

	// corsenv.Allowlist always falls back to the permissive dev origins when no
	// CORS env var is set (even for an empty fallback). That's fine outside
	// production, but in production an unset allowlist must stay empty so
	// Validate() fails closed rather than silently admitting localhost.
	origins := corsenv.Allowlist(corsenv.DefaultDevOrigins)
	if env == "production" {
		origins = ""
		for _, key := range corsenv.EnvKeys {
			if v := strings.TrimSpace(os.Getenv(key)); v != "" {
				origins = v
				break
			}
		}
	}
	var allowed []string
	for _, o := range strings.Split(origins, ",") {
		if t := strings.TrimSpace(o); t != "" {
			allowed = append(allowed, t)
		}
	}

	var proxies []string
	for _, p := range strings.Split(envStr("TRUSTED_PROXIES", ""), ",") {
		if t := strings.TrimSpace(p); t != "" {
			proxies = append(proxies, t)
		}
	}

	// Production never seeds. The demo workspace and the seeded gov_* rows were
	// purged from the platform and must not come back, so the environment check
	// wins over SEED_ON_STARTUP rather than merely setting its default.
	seedOnStartup := false
	if env != "production" {
		seedOnStartup = true
		if raw := strings.TrimSpace(os.Getenv("SEED_ON_STARTUP")); raw != "" {
			seedOnStartup = strings.EqualFold(raw, "true")
		}
	}

	return Config{
		ServiceName:     envStr("SERVICE_NAME", "contract-management"),
		Port:            envStr("PORT", "4103"),
		Environment:     env,
		ReadTimeout:     time.Duration(envInt("READ_TIMEOUT_SECONDS", 15)) * time.Second,
		WriteTimeout:    time.Duration(envInt("WRITE_TIMEOUT_SECONDS", 30)) * time.Second,
		ShutdownTimeout: time.Duration(envInt("SHUTDOWN_TIMEOUT_SECONDS", 30)) * time.Second,

		DatabaseURL: envStr("DATABASE_URL", ""),

		JWTIssuer: issuer,
		JWKSURL:   jwksURL,
		Audience:  envStr("AUDIENCE", "iag.contract-management"),

		ServiceClientID:     envStr("SERVICE_CLIENT_ID", "iag-contract-management"),
		ServiceClientSecret: envStr("SERVICE_CLIENT_SECRET", ""),
		AuthTokenURL:        envStr("AUTH_TOKEN_URL", strings.TrimRight(issuer, "/")+"/oauth/token"),
		UpstreamERP:         strings.TrimSpace(envStr("UPSTREAM_ERP", "")),
		ChatAPIURL:          strings.TrimRight(strings.TrimSpace(envStr("CHAT_API_URL", "")), "/"),

		AllowedOrigins:       allowed,
		RateLimitPerMin:      envInt("RATE_LIMIT_PER_MINUTE", 120),
		RedisURL:             strings.TrimSpace(envStr("REDIS_URL", "")),
		MaxBodyBytes:         int64(envInt("MAX_BODY_BYTES", 8*1024*1024)),
		TrustedProxies:       proxies,
		RequestTimeout:       time.Duration(envInt("REQUEST_TIMEOUT_SECONDS", 30)) * time.Second,
		SeedOnStartup:        seedOnStartup,
		ApprovalChainsFromDB: strings.EqualFold(strings.TrimSpace(os.Getenv("APPROVAL_CHAINS_FROM_DB")), "true"),
		RequestsOnPlatform:   strings.EqualFold(strings.TrimSpace(os.Getenv("REQUESTS_ON_PLATFORM")), "true"),
		S3: S3Config{
			Endpoint:  envStr("S3_ENDPOINT", ""),
			Region:    envStr("S3_REGION", "auto"),
			Bucket:    envStr("S3_BUCKET", ""),
			AccessKey: envStr("S3_ACCESS_KEY_ID", ""),
			SecretKey: envStr("S3_SECRET_ACCESS_KEY", ""),
			UseSSL:    !strings.EqualFold(envStr("S3_USE_SSL", "true"), "false"),
		},
	}
}

// Validate enforces production invariants.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if c.Audience == "" {
		return fmt.Errorf("AUDIENCE is required (e.g. iag.contract-management)")
	}
	if c.RequestsOnPlatform && !c.ApprovalChainsFromDB {
		return fmt.Errorf("REQUESTS_ON_PLATFORM needs APPROVAL_CHAINS_FROM_DB=true: requests are approved on the stored chains, and approving them on a built-in copy would leave nobody able to edit the chain that is in force")
	}
	if c.IsProduction() {
		var missing []string
		if c.ServiceClientSecret == "" {
			missing = append(missing, "SERVICE_CLIENT_SECRET")
		}
		if len(c.AllowedOrigins) == 0 {
			missing = append(missing, "ALLOWED_ORIGINS")
		}
		if len(missing) > 0 {
			return fmt.Errorf("invalid production config: %s", strings.Join(missing, ", "))
		}
	}
	return nil
}

// IsProduction reports whether the env is production.
func (c Config) IsProduction() bool { return c.Environment == "production" }

// GinMode returns the gin mode for this environment.
func (c Config) GinMode() string {
	if c.IsProduction() {
		return "release"
	}
	return "debug"
}

func envStr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
