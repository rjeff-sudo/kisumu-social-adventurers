package config_test

import (
	"strings"
	"testing"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
)

func validProductionEnv() map[string]string {
	return map[string]string{
		"APP_ENV":               "production",
		"APP_BASE_URL":          "https://kisumusocialadventures.co.ke",
		"HTTP_ADDR":             "127.0.0.1:8080",
		"DATABASE_URL":          "postgres://ksa_app:StrongProdPassword_2026!@127.0.0.1:5432/ksa_prod?sslmode=require",
		"SESSION_COOKIE_NAME":   "ksa_session",
		"SESSION_IDLE_DAYS":     "30",
		"SESSION_MAX_DAYS":      "90",
		"MPESA_ENV":             "production",
		"MPESA_CONSUMER_KEY":    "prod_consumer_key_xyz123",
		"MPESA_CONSUMER_SECRET": "prod_consumer_secret_abc456",
		"MPESA_SHORTCODE":       "4099887",
		"MPESA_PASSKEY":         "prod_secret_passkey_real_production_value",
		"MPESA_TXN_TYPE":        "CustomerPayBillOnline",
		"MPESA_CALLBACK_SECRET": "strong-production-callback-secret-xyz-987654",
		"EMAIL_PROVIDER":        "resend",
		"EMAIL_API_KEY":         "re_1234567890abcdef",
		"EMAIL_FROM":            "no-reply@kisumusocialadventures.co.ke",
		"UPLOAD_DIR":            "/var/data/ksa/uploads",
		"LOG_LEVEL":             "info",
	}
}

func mapLookup(m map[string]string) func(string) string {
	return func(key string) string {
		return m[key]
	}
}

func TestDevelopmentDefaults(t *testing.T) {
	// Empty environment should use dev defaults without error
	cfg, err := config.LoadWithLookup(mapLookup(map[string]string{}))
	if err != nil {
		t.Fatalf("expected development config to load successfully, got: %v", err)
	}

	if cfg.AppEnv != "development" {
		t.Errorf("expected AppEnv 'development', got '%s'", cfg.AppEnv)
	}
	if cfg.AppBaseURL != config.DefaultLocalBaseURL {
		t.Errorf("expected default base URL '%s', got '%s'", config.DefaultLocalBaseURL, cfg.AppBaseURL)
	}
	if cfg.DatabaseURL != config.DevDatabaseURL {
		t.Errorf("expected default dev database URL, got '%s'", cfg.DatabaseURL)
	}
	if cfg.MpesaSecretHook != config.DevCallbackSecret {
		t.Errorf("expected default dev callback secret, got '%s'", cfg.MpesaSecretHook)
	}
	if cfg.MpesaPasskey != config.SafaricomSandboxKey {
		t.Errorf("expected default sandbox passkey, got '%s'", cfg.MpesaPasskey)
	}
	if cfg.EmailProvider != "log" {
		t.Errorf("expected default email provider 'log', got '%s'", cfg.EmailProvider)
	}
	if cfg.EmailFrom != "no-reply@kisumusocialadventures.co.ke" {
		t.Errorf("expected correct domain spelling 'adventures', got '%s'", cfg.EmailFrom)
	}
	if cfg.UploadDir != config.DefaultDevUploadDir {
		t.Errorf("expected default dev upload dir '%s', got '%s'", config.DefaultDevUploadDir, cfg.UploadDir)
	}
}

func TestProductionRefusesDefaultsWhenUnset(t *testing.T) {
	env := map[string]string{
		"APP_ENV": "production",
	}

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected production with unset variables to fail, but it succeeded")
	}

	errStr := err.Error()
	expectedMissing := []string{
		"DATABASE_URL is required",
		"APP_BASE_URL is required in production",
		"MPESA_CALLBACK_SECRET is required in production",
		"EMAIL_FROM is required in production",
		"UPLOAD_DIR is required in production",
		"EMAIL_PROVIDER is required in production",
	}

	for _, expected := range expectedMissing {
		if !strings.Contains(errStr, expected) {
			t.Errorf("expected error to contain %q, but got:\n%s", expected, errStr)
		}
	}
}

func TestProductionRejectsDevCallbackSecret(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_CALLBACK_SECRET"] = "devsecret-ksadevtoken-2026"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with dev callback secret in production")
	}
	if !strings.Contains(err.Error(), "dev callback secret") && !strings.Contains(err.Error(), "hardcoded dev secret") {
		t.Errorf("expected error mentioning dev callback secret, got: %v", err)
	}
}

func TestProductionRejectsDevDatabasePassword(t *testing.T) {
	env := validProductionEnv()
	env["DATABASE_URL"] = "postgres://ksa_owner:ksa_dev_password@db.example.com/ksa"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with ksa_dev_password in production")
	}
	if !strings.Contains(err.Error(), "ksa_dev_password") {
		t.Errorf("expected error mentioning ksa_dev_password, got: %v", err)
	}
}

func TestProductionRejectsEmailProviderLog(t *testing.T) {
	env := validProductionEnv()
	env["EMAIL_PROVIDER"] = "log"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with EMAIL_PROVIDER=log in production")
	}
	if !strings.Contains(err.Error(), "EMAIL_PROVIDER cannot be 'log' in production") {
		t.Errorf("expected error about EMAIL_PROVIDER=log, got: %v", err)
	}
}

func TestProductionRejectsUnimplementedEmailProvider(t *testing.T) {
	env := validProductionEnv()
	env["EMAIL_PROVIDER"] = "smtp"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with unimplemented EMAIL_PROVIDER=smtp in production")
	}
	if !strings.Contains(err.Error(), "only 'resend' is implemented") {
		t.Errorf("expected error about unimplemented email provider, got: %v", err)
	}
}

func TestProductionRejectsMisspelledEmailFrom(t *testing.T) {
	env := validProductionEnv()
	env["EMAIL_FROM"] = "no-reply@kisumusocialadventurers.co.ke" // with 'adventurers'

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with misspelled EMAIL_FROM domain in production")
	}
	if !strings.Contains(err.Error(), "adventurers") {
		t.Errorf("expected error mentioning misspelled domain 'adventurers', got: %v", err)
	}
}

func TestProductionRejectsDevUploadDir(t *testing.T) {
	env := validProductionEnv()
	env["UPLOAD_DIR"] = "./uploads"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with UPLOAD_DIR=./uploads in production")
	}
	if !strings.Contains(err.Error(), "UPLOAD_DIR cannot use the dev default") {
		t.Errorf("expected error mentioning dev default upload dir, got: %v", err)
	}
}

func TestProductionRejectsLocalhostBaseURL(t *testing.T) {
	env := validProductionEnv()
	env["APP_BASE_URL"] = "http://localhost:8080"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with localhost APP_BASE_URL in production")
	}
	if !strings.Contains(err.Error(), "APP_BASE_URL cannot use localhost") {
		t.Errorf("expected error mentioning localhost in APP_BASE_URL, got: %v", err)
	}
}

func TestProductionRejectsSandboxPasskeyWhenMpesaEnvIsProduction(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_ENV"] = "production"
	env["MPESA_PASSKEY"] = config.SafaricomSandboxKey

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure when using sandbox passkey with MPESA_ENV=production")
	}
	if !strings.Contains(err.Error(), "MPESA_PASSKEY cannot use Safaricom public sandbox passkey in production") {
		t.Errorf("expected error mentioning sandbox passkey, got: %v", err)
	}
}

func TestProductionAllowsSandboxPasskeyWhenMpesaEnvIsSandbox(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_ENV"] = "sandbox"
	env["MPESA_PASSKEY"] = config.SafaricomSandboxKey

	cfg, err := config.LoadWithLookup(mapLookup(env))
	if err != nil {
		t.Fatalf("expected sandbox passkey to be allowed when MPESA_ENV=sandbox in production, got: %v", err)
	}
	if cfg.MpesaPasskey != config.SafaricomSandboxKey {
		t.Errorf("expected passkey %s, got %s", config.SafaricomSandboxKey, cfg.MpesaPasskey)
	}
}

func TestProductionRejectsNonHTTPSBaseURL(t *testing.T) {
	env := validProductionEnv()
	env["APP_BASE_URL"] = "http://kisumusocialadventures.co.ke"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure with non-https APP_BASE_URL in production")
	}
	if !strings.Contains(err.Error(), "APP_BASE_URL must use https:// in production") {
		t.Errorf("expected error about https:// required, got: %v", err)
	}
}

func TestProductionRequiresDarajaKeysInSandbox(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_ENV"] = "sandbox"
	delete(env, "MPESA_CONSUMER_KEY")
	delete(env, "MPESA_CONSUMER_SECRET")
	delete(env, "MPESA_SHORTCODE")

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure when Daraja keys missing in production sandbox")
	}
	errStr := err.Error()
	if !strings.Contains(errStr, "MPESA_CONSUMER_KEY is required in production") {
		t.Errorf("expected error to contain MPESA_CONSUMER_KEY required, got: %s", errStr)
	}
	if !strings.Contains(errStr, "MPESA_CONSUMER_SECRET is required in production") {
		t.Errorf("expected error to contain MPESA_CONSUMER_SECRET required, got: %s", errStr)
	}
	if !strings.Contains(errStr, "MPESA_SHORTCODE is required in production") {
		t.Errorf("expected error to contain MPESA_SHORTCODE required, got: %s", errStr)
	}
}

func TestProductionValidConfigSucceeds(t *testing.T) {
	env := validProductionEnv()

	cfg, err := config.LoadWithLookup(mapLookup(env))
	if err != nil {
		t.Fatalf("expected valid production config to succeed, got: %v", err)
	}

	if cfg.AppEnv != "production" {
		t.Errorf("expected AppEnv 'production', got '%s'", cfg.AppEnv)
	}
	if cfg.AppBaseURL != "https://kisumusocialadventures.co.ke" {
		t.Errorf("expected AppBaseURL 'https://kisumusocialadventures.co.ke', got '%s'", cfg.AppBaseURL)
	}
	if cfg.MpesaSecretHook != "strong-production-callback-secret-xyz-987654" {
		t.Errorf("expected MpesaSecretHook to be loaded, got '%s'", cfg.MpesaSecretHook)
	}
	if cfg.EmailProvider != "resend" {
		t.Errorf("expected EmailProvider 'resend', got '%s'", cfg.EmailProvider)
	}
	if cfg.UploadDir != "/var/data/ksa/uploads" {
		t.Errorf("expected UploadDir '/var/data/ksa/uploads', got '%s'", cfg.UploadDir)
	}
}

func TestProductionBuyGoodsRequiresTillNumber(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_ENV"] = "production"
	env["MPESA_TXN_TYPE"] = "CustomerBuyGoodsOnline"
	delete(env, "MPESA_TILL_NUMBER")

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure when MPESA_TILL_NUMBER is missing for CustomerBuyGoodsOnline in production")
	}
	if !strings.Contains(err.Error(), "MPESA_TILL_NUMBER is required") {
		t.Errorf("expected error about MPESA_TILL_NUMBER required, got: %v", err)
	}
}

func TestProductionTillNumberRequiresBuyGoodsTxnType(t *testing.T) {
	env := validProductionEnv()
	env["MPESA_TILL_NUMBER"] = "123456"
	env["MPESA_TXN_TYPE"] = "CustomerPayBillOnline"

	_, err := config.LoadWithLookup(mapLookup(env))
	if err == nil {
		t.Fatal("expected failure when MPESA_TILL_NUMBER is set without CustomerBuyGoodsOnline")
	}
	if !strings.Contains(err.Error(), "MPESA_TXN_TYPE must be CustomerBuyGoodsOnline") {
		t.Errorf("expected error about MPESA_TXN_TYPE, got: %v", err)
	}
}

func TestTillNumberFormatAndValidBuyGoods(t *testing.T) {
	for _, bad := range []string{"1234", "123456789", "1234a", "12 345"} {
		env := validProductionEnv()
		env["MPESA_TXN_TYPE"] = "CustomerBuyGoodsOnline"
		env["MPESA_TILL_NUMBER"] = bad
		if _, err := config.LoadWithLookup(mapLookup(env)); err == nil {
			t.Errorf("expected error for invalid MPESA_TILL_NUMBER %q", bad)
		}
	}

	env := validProductionEnv()
	env["MPESA_TXN_TYPE"] = "CustomerBuyGoodsOnline"
	env["MPESA_TILL_NUMBER"] = "654321"
	cfg, err := config.LoadWithLookup(mapLookup(env))
	if err != nil {
		t.Fatalf("expected valid BuyGoods production config to succeed, got: %v", err)
	}
	if cfg.MpesaTillNumber != "654321" {
		t.Errorf("expected MpesaTillNumber '654321', got %q", cfg.MpesaTillNumber)
	}
}
