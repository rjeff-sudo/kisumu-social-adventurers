package config

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DevDatabaseURL      = "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"
	DevCallbackSecret   = "devsecret-ksadevtoken-2026"
	SafaricomSandboxKey = "bfb279f9aa9bdbcf158e97dd71a467cd2e0c893059b10f78e6b72ada1ed2c919"
	DefaultEmailFrom    = "no-reply@kisumusocialadventures.co.ke"
	DefaultDevUploadDir = "./uploads"
	DefaultLocalBaseURL = "http://localhost:8080"
	DefaultDevHTTPAddr  = "127.0.0.1:8080"
)

type Config struct {
	AppEnv          string
	AppBaseURL      string
	HTTPAddr        string
	DatabaseURL     string
	CookieName      string
	SessionIdle     time.Duration
	SessionMax      time.Duration
	MpesaEnv        string
	MpesaKey        string
	MpesaSecret     string
	MpesaShortcode  string
	MpesaTillNumber string
	MpesaPasskey    string
	MpesaTxnType    string
	MpesaSecretHook string
	EmailProvider   string
	EmailAPIKey     string
	EmailFrom       string
	UploadDir       string
	LogLevel        string
}

func Load() (*Config, error) {
	loadDotEnv(".env")
	return LoadWithLookup(os.Getenv)
}

func LoadWithLookup(lookup func(string) string) (*Config, error) {
	get := func(key, defaultVal string) string {
		if val := lookup(key); val != "" {
			return val
		}
		return defaultVal
	}

	getInt := func(key string, defaultVal int) int {
		if val := lookup(key); val != "" {
			if i, err := strconv.Atoi(val); err == nil {
				return i
			}
		}
		return defaultVal
	}

	appEnv := get("APP_ENV", "development")
	isProd := appEnv == "production"

	// HTTP address
	httpAddr := lookup("HTTP_ADDR")
	if httpAddr == "" {
		if port := lookup("PORT"); port != "" {
			httpAddr = "0.0.0.0:" + port
		} else {
			httpAddr = DefaultDevHTTPAddr
		}
	}

	// App Base URL:
	// In production, no hardcoded localhost default!
	var appBaseURL string
	if isProd {
		appBaseURL = lookup("APP_BASE_URL")
	} else {
		appBaseURL = lookup("APP_BASE_URL")
		if appBaseURL == "" {
			if renderURL := lookup("RENDER_EXTERNAL_URL"); renderURL != "" {
				appBaseURL = renderURL
			} else {
				appBaseURL = DefaultLocalBaseURL
			}
		}
	}

	// Database URL:
	// In production, no hardcoded dev database URL default!
	var databaseURL string
	if isProd {
		databaseURL = lookup("DATABASE_URL")
	} else {
		databaseURL = get("DATABASE_URL", DevDatabaseURL)
	}

	// Safaricom Daraja M-Pesa
	mpesaEnv := get("MPESA_ENV", "sandbox")
	mpesaKey := lookup("MPESA_CONSUMER_KEY")
	mpesaSecret := lookup("MPESA_CONSUMER_SECRET")

	var mpesaShortcode string
	if isProd {
		mpesaShortcode = lookup("MPESA_SHORTCODE")
	} else {
		mpesaShortcode = get("MPESA_SHORTCODE", "174379")
	}

	// Passkey:
	// If mpesaEnv is sandbox, allow default sandbox passkey in dev.
	// In production, never default to sandbox passkey unless MPESA_ENV=sandbox.
	var mpesaPasskey string
	if mpesaEnv == "sandbox" {
		mpesaPasskey = get("MPESA_PASSKEY", SafaricomSandboxKey)
	} else {
		mpesaPasskey = lookup("MPESA_PASSKEY")
	}

	mpesaTxnType := get("MPESA_TXN_TYPE", "CustomerPayBillOnline")
	mpesaTillNumber := strings.TrimSpace(lookup("MPESA_TILL_NUMBER"))

	// Callback Secret:
	// In production, no hardcoded dev secret!
	var mpesaCallbackSecret string
	if isProd {
		mpesaCallbackSecret = lookup("MPESA_CALLBACK_SECRET")
	} else {
		mpesaCallbackSecret = get("MPESA_CALLBACK_SECRET", DevCallbackSecret)
	}

	// Email Provider:
	// In production, no hardcoded "log" default!
	var emailProvider string
	if isProd {
		emailProvider = lookup("EMAIL_PROVIDER")
	} else {
		emailProvider = get("EMAIL_PROVIDER", "log")
	}

	emailAPIKey := lookup("EMAIL_API_KEY")

	// Email From:
	// In dev: defaults to DefaultEmailFrom ("no-reply@kisumusocialadventures.co.ke")
	// In prod: must be explicitly provided
	var emailFrom string
	if isProd {
		emailFrom = lookup("EMAIL_FROM")
	} else {
		emailFrom = get("EMAIL_FROM", DefaultEmailFrom)
	}

	// Upload Directory:
	// In production, no hardcoded dev "./uploads" default!
	var uploadDir string
	if isProd {
		uploadDir = lookup("UPLOAD_DIR")
	} else {
		uploadDir = get("UPLOAD_DIR", DefaultDevUploadDir)
	}

	cfg := &Config{
		AppEnv:          appEnv,
		AppBaseURL:      appBaseURL,
		HTTPAddr:        httpAddr,
		DatabaseURL:     databaseURL,
		CookieName:      get("SESSION_COOKIE_NAME", "ksa_session"),
		SessionIdle:     time.Duration(getInt("SESSION_IDLE_DAYS", 30)) * 24 * time.Hour,
		SessionMax:      time.Duration(getInt("SESSION_MAX_DAYS", 90)) * 24 * time.Hour,
		MpesaEnv:        mpesaEnv,
		MpesaKey:        mpesaKey,
		MpesaSecret:     mpesaSecret,
		MpesaShortcode:  mpesaShortcode,
		MpesaTillNumber: mpesaTillNumber,
		MpesaPasskey:    mpesaPasskey,
		MpesaTxnType:    mpesaTxnType,
		MpesaSecretHook: mpesaCallbackSecret,
		EmailProvider:   emailProvider,
		EmailAPIKey:     emailAPIKey,
		EmailFrom:       emailFrom,
		UploadDir:       uploadDir,
		LogLevel:        get("LOG_LEVEL", "info"),
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (cfg *Config) Validate() error {
	var errs []error

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	if cfg.MpesaTillNumber != "" && !isValidTillNumber(cfg.MpesaTillNumber) {
		errs = append(errs, errors.New("MPESA_TILL_NUMBER must be 5 to 8 digits"))
	}

	if cfg.AppEnv == "production" {
		// 1. Refuse to start unless DATABASE_URL is set to a non-default, secure value
		if cfg.DatabaseURL == DevDatabaseURL || strings.Contains(cfg.DatabaseURL, "ksa_dev_password") {
			errs = append(errs, errors.New("DATABASE_URL cannot use insecure development credentials (ksa_dev_password) in production"))
		}

		// 2. Refuse to start unless APP_BASE_URL is set to non-default, non-localhost
		if cfg.AppBaseURL == "" {
			errs = append(errs, errors.New("APP_BASE_URL is required in production"))
		} else {
			if cfg.AppBaseURL == DefaultLocalBaseURL || strings.Contains(cfg.AppBaseURL, "localhost") || strings.Contains(cfg.AppBaseURL, "127.0.0.1") {
				errs = append(errs, fmt.Errorf("APP_BASE_URL cannot use localhost in production (got: %s)", cfg.AppBaseURL))
			}
			u, err := url.Parse(cfg.AppBaseURL)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				errs = append(errs, fmt.Errorf("APP_BASE_URL must use https:// in production, got: %s", cfg.AppBaseURL))
			}
		}

		// 3. Refuse to start unless MPESA_CALLBACK_SECRET is set to non-default value
		if cfg.MpesaSecretHook == "" {
			errs = append(errs, errors.New("MPESA_CALLBACK_SECRET is required in production"))
		} else if cfg.MpesaSecretHook == DevCallbackSecret || strings.Contains(cfg.MpesaSecretHook, "devsecret") || strings.Contains(cfg.MpesaSecretHook, "ksadevtoken") {
			errs = append(errs, errors.New("MPESA_CALLBACK_SECRET cannot use the hardcoded dev secret in production"))
		} else if len(cfg.MpesaSecretHook) < 16 {
			errs = append(errs, errors.New("MPESA_CALLBACK_SECRET must be at least 16 characters in production for cryptographic security"))
		}

		// 4. Refuse to start unless EMAIL_FROM is set to a non-default, properly spelled value
		if cfg.EmailFrom == "" {
			errs = append(errs, errors.New("EMAIL_FROM is required in production"))
		} else if strings.Contains(cfg.EmailFrom, "adventurers") {
			errs = append(errs, fmt.Errorf("EMAIL_FROM contains misspelled domain 'adventurers'; must use 'kisumusocialadventures.co.ke' (got: %s)", cfg.EmailFrom))
		}

		// 5. Refuse to start unless UPLOAD_DIR is set to a non-default value
		if cfg.UploadDir == "" {
			errs = append(errs, errors.New("UPLOAD_DIR is required in production"))
		} else if cfg.UploadDir == DefaultDevUploadDir || cfg.UploadDir == "uploads" {
			errs = append(errs, fmt.Errorf("UPLOAD_DIR cannot use the dev default '%s' in production; must be set to a dedicated absolute path (e.g. /var/data/ksa/uploads)", cfg.UploadDir))
		}

		// 6. Daraja configuration in production
		if cfg.MpesaKey == "" {
			errs = append(errs, errors.New("MPESA_CONSUMER_KEY is required in production"))
		}
		if cfg.MpesaSecret == "" {
			errs = append(errs, errors.New("MPESA_CONSUMER_SECRET is required in production"))
		}
		if cfg.MpesaShortcode == "" {
			errs = append(errs, errors.New("MPESA_SHORTCODE is required in production"))
		}

		if cfg.MpesaEnv != "sandbox" {
			if cfg.MpesaPasskey == "" {
				errs = append(errs, errors.New("MPESA_PASSKEY is required when MPESA_ENV is not sandbox"))
			} else if cfg.MpesaPasskey == SafaricomSandboxKey {
				errs = append(errs, errors.New("MPESA_PASSKEY cannot use Safaricom public sandbox passkey in production"))
			}
		}
		if cfg.MpesaEnv == "production" && cfg.MpesaTxnType == "CustomerBuyGoodsOnline" && cfg.MpesaTillNumber == "" {
			errs = append(errs, errors.New("MPESA_TILL_NUMBER is required when MPESA_ENV is production and MPESA_TXN_TYPE is CustomerBuyGoodsOnline"))
		}
		if cfg.MpesaTillNumber != "" && cfg.MpesaTxnType != "CustomerBuyGoodsOnline" {
			errs = append(errs, errors.New("MPESA_TXN_TYPE must be CustomerBuyGoodsOnline when MPESA_TILL_NUMBER is set"))
		}

		// 7. Reject EMAIL_PROVIDER=log or unimplemented providers in production
		if cfg.EmailProvider == "" {
			errs = append(errs, errors.New("EMAIL_PROVIDER is required in production (e.g. 'resend')"))
		} else if cfg.EmailProvider == "log" {
			errs = append(errs, errors.New("EMAIL_PROVIDER cannot be 'log' in production; this leaks reset links and tickets into server logs"))
		} else if cfg.EmailProvider != "resend" {
			errs = append(errs, fmt.Errorf("unsupported EMAIL_PROVIDER %q in production: only 'resend' is implemented", cfg.EmailProvider))
		} else if cfg.EmailAPIKey == "" {
			errs = append(errs, errors.New("EMAIL_API_KEY is required when EMAIL_PROVIDER is 'resend'"))
		}
	}

	return errors.Join(errs...)
}

func isValidTillNumber(s string) bool {
	if len(s) < 5 || len(s) > 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func loadDotEnv(filenames ...string) {
	for _, fn := range filenames {
		f, err := os.Open(fn)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				k := strings.TrimSpace(parts[0])
				v := strings.TrimSpace(parts[1])
				// Don't overwrite if already set in environment
				if os.Getenv(k) == "" {
					_ = os.Setenv(k, v)
				}
			}
		}
		_ = f.Close()
	}
}
