// Package testutil provides collision-free synthetic test identifiers (phones,
// emails, slugs, booking references, M-Pesa receipts, and IPs) constructed
// from a per-process cryptographic random prefix plus an atomic sequence counter,
// along with isolated per-package-run PostgreSQL schemas that drop themselves
// on teardown so tests leave no leftover rows.
package testutil

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
)

const (
	defaultTestDBURL = "postgres://ksa_owner:ksa_dev_password@localhost:5435/ksa?sslmode=disable"
	refAlphabet      = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	rcptAlphabet     = "ABCDEFGHJKLMNPQRSTUVWXYZ0123456789"
)

var (
	seq           atomic.Uint64
	runHex        string
	phoneStride   uint64
	refPrefix     string
	receiptPrefix string
	ipOctet       uint8

	schemaMu      sync.Mutex
	schemaDSN     string
	schemaInitErr error
)

func init() {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		binary.BigEndian.PutUint64(raw[:], uint64(time.Now().UnixNano()))
	}
	runHex = hex.EncodeToString(raw[:4])

	v1 := binary.BigEndian.Uint32(raw[:4])
	v2 := binary.BigEndian.Uint32(raw[4:])

	// 20,000 non-overlapping strides of 10,000 numbers across 200,000,000 valid Kenyan numbers (^254[17][0-9]{8}$).
	phoneStride = uint64(1+v1%19999) * 10000

	refPrefix = string([]byte{
		refAlphabet[int(v1)%len(refAlphabet)],
		refAlphabet[int(v1>>8)%len(refAlphabet)],
	})

	receiptPrefix = string([]byte{
		rcptAlphabet[int(v2)%len(rcptAlphabet)],
		rcptAlphabet[int(v2>>6)%len(rcptAlphabet)],
		rcptAlphabet[int(v2>>12)%len(rcptAlphabet)],
		rcptAlphabet[int(v2>>18)%len(rcptAlphabet)],
	})

	ipOctet = uint8(10 + (v2>>24)%230)
}

// NextSeq returns the next strictly increasing process-wide test sequence number.
func NextSeq() uint64 {
	return seq.Add(1)
}

// RunID returns the per-process random hex prefix.
func RunID() string {
	return runHex
}

// NextPhone returns a valid unique Kenyan MSISDN matching ^254[17][0-9]{8}$.
func NextPhone() string {
	n := seq.Add(1) - 1
	slot := (phoneStride + n) % 200000000
	if slot < 100000000 {
		return fmt.Sprintf("2547%08d", slot)
	}
	return fmt.Sprintf("2541%08d", slot-100000000)
}

// NextLocalPhone returns an 07.../01... local variant of NextPhone.
func NextLocalPhone() string {
	p := NextPhone()
	return "0" + p[3:]
}

func cleanAlphaNum(s, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func cleanSlug(s, fallback string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	return out
}

// NextEmail returns a unique email address combining label, per-run prefix, and atomic counter.
func NextEmail(label string) string {
	return fmt.Sprintf("%s_%s_%d@example.com", cleanAlphaNum(label, "user"), runHex, seq.Add(1))
}

// NextSlug returns a unique event slug matching ^[a-z0-9]+(-[a-z0-9]+)*$.
func NextSlug(label string) string {
	return fmt.Sprintf("%s-%s-%d", cleanSlug(label, "event"), runHex, seq.Add(1))
}

// NextBookingRef returns a unique booking reference matching ^KSA-[A-HJ-NP-Z2-9]{6}$.
func NextBookingRef() string {
	n := seq.Add(1)
	buf := make([]byte, 4)
	for i := 3; i >= 0; i-- {
		buf[i] = refAlphabet[n%uint64(len(refAlphabet))]
		n /= uint64(len(refAlphabet))
	}
	return "KSA-" + refPrefix + string(buf)
}

// NextReceipt10 returns a unique 10-character uppercase alphanumeric M-Pesa receipt matching ^[A-Z0-9]{10}$.
func NextReceipt10() string {
	n := seq.Add(1) % 1000000
	return fmt.Sprintf("%s%06d", receiptPrefix, n)
}

// NextCheckoutID returns a unique Daraja CheckoutRequestID.
func NextCheckoutID(label string) string {
	return fmt.Sprintf("ws_CO_%s_%s_%d", strings.ToUpper(cleanAlphaNum(label, "CHK")), runHex, seq.Add(1))
}

// NextMerchantID returns a unique Daraja MerchantRequestID.
func NextMerchantID(label string) string {
	return fmt.Sprintf("MRQ_%s_%s_%d", strings.ToUpper(cleanAlphaNum(label, "REQ")), runHex, seq.Add(1))
}

// NextDedupeKey returns a unique notification dedupe key.
func NextDedupeKey(label string) string {
	return fmt.Sprintf("test:%s:%s:%d", cleanSlug(label, "notif"), runHex, seq.Add(1))
}

// NextIP returns a distinct private 10.x.y.z IPv4 address for rate-limit tests.
func NextIP() string {
	n := seq.Add(1)
	return fmt.Sprintf("10.%d.%d.%d", ipOctet, (n>>8)%250+1, n%250+1)
}

func baseDBURL() string {
	if u := strings.TrimSpace(os.Getenv("DATABASE_URL")); u != "" {
		return u
	}
	return defaultTestDBURL
}

func withSearchPath(rawURL, schema string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func findMigrationsDir() (string, error) {
	candidates := []string{
		"migrations",
		filepath.Join("..", "migrations"),
		filepath.Join("..", "..", "migrations"),
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("could not locate migrations directory")
}

// RunTestMain provisions an isolated per-package PostgreSQL schema running all
// UP migrations (excluding role grants in 0007_grants.sql), executes m.Run(),
// and drops the ephemeral schema on exit so tests leave zero rows behind.
func RunTestMain(m *testing.M, pkg string) int {
	baseURL := baseDBURL()
	schemaName := fmt.Sprintf("test_%s_%s", cleanAlphaNum(pkg, "pkg"), runHex)

	sqlBase, err := sql.Open("pgx", baseURL)
	if err != nil {
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("open base db: %w", err)
		schemaMu.Unlock()
		return m.Run()
	}
	defer sqlBase.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := sqlBase.PingContext(ctx); err != nil {
		cancel()
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("ping base db (%s): %w", baseURL, err)
		schemaMu.Unlock()
		return m.Run()
	}

	// Ensure shared extensions exist once in public without concurrent CREATE EXTENSION locks per schema.
	var extCount int
	_ = sqlBase.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_extension WHERE extname IN ('citext', 'pgcrypto')").Scan(&extCount)

	if _, err := sqlBase.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schemaName)); err != nil {
		cancel()
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("create test schema %s: %w", schemaName, err)
		schemaMu.Unlock()
		return m.Run()
	}
	cancel()

	defer func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_, _ = sqlBase.ExecContext(dropCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS "%s" CASCADE`, schemaName))
	}()

	isolatedURL, err := withSearchPath(baseURL, schemaName)
	if err != nil {
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("build schema DSN: %w", err)
		schemaMu.Unlock()
		return m.Run()
	}

	migDir, err := findMigrationsDir()
	if err != nil {
		schemaMu.Lock()
		schemaInitErr = err
		schemaMu.Unlock()
		return m.Run()
	}

	entries, err := os.ReadDir(migDir)
	if err != nil {
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("read migrations dir: %w", err)
		schemaMu.Unlock()
		return m.Run()
	}

	mapFS := make(fstest.MapFS)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		if entry.Name() == "0007_grants.sql" {
			// Ephemeral test schema runs as ksa_owner; skip public GRANT/ALTER DEFAULT PRIVILEGES.
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(migDir, entry.Name()))
		if readErr != nil {
			schemaMu.Lock()
			schemaInitErr = fmt.Errorf("read migration %s: %w", entry.Name(), readErr)
			schemaMu.Unlock()
			return m.Run()
		}
		content := string(raw)
		if entry.Name() == "0001_extensions_and_helpers.sql" && extCount >= 2 {
			content = strings.ReplaceAll(content, "CREATE EXTENSION IF NOT EXISTS citext;", "-- citext already installed in public")
			content = strings.ReplaceAll(content, "CREATE EXTENSION IF NOT EXISTS pgcrypto;", "-- pgcrypto already installed in public")
		}
		mapFS[entry.Name()] = &fstest.MapFile{Data: []byte(content)}
	}

	sqlSchema, err := sql.Open("pgx", isolatedURL)
	if err != nil {
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("open schema db: %w", err)
		schemaMu.Unlock()
		return m.Run()
	}
	goose.SetLogger(goose.NopLogger())
	goose.SetTableName(schemaName + ".goose_db_version")
	if err := goose.SetDialect("postgres"); err != nil {
		_ = sqlSchema.Close()
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("set goose dialect: %w", err)
		schemaMu.Unlock()
		return m.Run()
	}
	goose.SetBaseFS(mapFS)
	if err := goose.Up(sqlSchema, "."); err != nil {
		_ = sqlSchema.Close()
		schemaMu.Lock()
		schemaInitErr = fmt.Errorf("migrate test schema %s: %w", schemaName, err)
		schemaMu.Unlock()
		return m.Run()
	}
	for _, tbl := range []string{"users", "events", "bookings", "payments", "notifications"} {
		var reg sql.NullString
		if err := sqlSchema.QueryRowContext(context.Background(), "SELECT to_regclass($1)", schemaName+"."+tbl).Scan(&reg); err != nil || !reg.Valid {
			_ = sqlSchema.Close()
			schemaMu.Lock()
			schemaInitErr = fmt.Errorf("verify isolated table %s.%s: reg=%v err=%v", schemaName, tbl, reg, err)
			schemaMu.Unlock()
			return m.Run()
		}
	}
	_ = sqlSchema.Close()

	schemaMu.Lock()
	schemaDSN = isolatedURL
	schemaInitErr = nil
	schemaMu.Unlock()

	return m.Run()
}

// ConnectTestDB connects to the package's isolated per-run PostgreSQL schema
// (or fails immediately with t.Fatalf if Postgres/schema initialization failed).
func ConnectTestDB(t *testing.T) *db.DB {
	t.Helper()

	schemaMu.Lock()
	dsn := schemaDSN
	initErr := schemaInitErr
	schemaMu.Unlock()

	if initErr != nil {
		t.Fatalf("test database setup failed: %v", initErr)
		return nil
	}
	if dsn == "" {
		dsn = baseDBURL()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	database, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("cannot connect to test Postgres (%s): %v", dsn, err)
		return nil
	}
	t.Cleanup(func() {
		database.Close()
	})
	return database
}
