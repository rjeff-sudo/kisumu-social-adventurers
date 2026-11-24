package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AppEnv        string
	AppBaseURL    string
	HTTPAddr      string
	DatabaseURL   string
	CookieName    string
	SessionIdle   time.Duration
	SessionMax    time.Duration
	MpesaEnv      string
	MpesaKey      string
	MpesaSecret   string
	MpesaShortcode string
	MpesaPasskey  string
	MpesaTxnType  string
	MpesaSecretHook string
	EmailProvider string
	EmailAPIKey   string
	EmailFrom     string
	UploadDir     string
	LogLevel      string
}

func Load() (*Config, error) {
	loadDotEnv(".env")

	httpAddr := getEnv("HTTP_ADDR", "")
	if httpAddr == "" {
		if port := os.Getenv("PORT"); port != "" {
			httpAddr = "0.0.0.0:" + port
		} else {
			httpAddr = "127.0.0.1:8080"
		}
	}

	appBaseURL := getEnv("APP_BASE_URL", "")
	if appBaseURL == "" {
		if renderURL := os.Getenv("RENDER_EXTERNAL_URL"); renderURL != "" {
			appBaseURL = renderURL
		} else {
			appBaseURL = "http://localhost:8080"
		}
	}

	cfg := &Config{
		AppEnv:          getEnv("APP_ENV", "development"),
		AppBaseURL:      appBaseURL,
		HTTPAddr:        httpAddr,
		DatabaseURL:     getEnv("DATABASE_URL", "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"),
		CookieName:      getEnv("SESSION_COOKIE_NAME", "ksa_session"),
		SessionIdle:     time.Duration(getEnvInt("SESSION_IDLE_DAYS", 30)) * 24 * time.Hour,
		SessionMax:      time.Duration(getEnvInt("SESSION_MAX_DAYS", 90)) * 24 * time.Hour,
		MpesaEnv:        getEnv("MPESA_ENV", "sandbox"),
		MpesaKey:        os.Getenv("MPESA_CONSUMER_KEY"),
		MpesaSecret:     os.Getenv("MPESA_CONSUMER_SECRET"),
		MpesaShortcode:  getEnv("MPESA_SHORTCODE", "174379"),
		MpesaPasskey:    getEnv("MPESA_PASSKEY", "bfb279f9aa9bdbcf158e97dd71a467cd2e0c893059b10f78e6b72ada1ed2c919"),
		MpesaTxnType:    getEnv("MPESA_TXN_TYPE", "CustomerPayBillOnline"),
		MpesaSecretHook: getEnv("MPESA_CALLBACK_SECRET", "devsecret-ksadevtoken-2026"),
		EmailProvider:   getEnv("EMAIL_PROVIDER", "log"),
		EmailAPIKey:     os.Getenv("EMAIL_API_KEY"),
		EmailFrom:       getEnv("EMAIL_FROM", "no-reply@kisumusocialadventurers.co.ke"),
		UploadDir:       getEnv("UPLOAD_DIR", "./uploads"),
		LogLevel:        getEnv("LOG_LEVEL", "info"),
	}

	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}

	return cfg, nil
}

func getEnv(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func getEnvInt(key string, defaultVal int) int {
	if val := os.Getenv(key); val != "" {
		if i, err := strconv.Atoi(val); err == nil {
			return i
		}
	}
	return defaultVal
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
