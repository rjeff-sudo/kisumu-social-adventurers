# Kisumu Social Adventures

Production web application for Kisumu Social Adventures — an outdoor adventures, expeditions, Lake Victoria boat cruises, and weekend safari booking platform based in Kisumu, Kenya.

Built with **Go (standard library `net/http` Go 1.22+ pattern routing, `html/template`)**, **PostgreSQL 16 (`pgx/v5`, `sqlc`)**, **Tailwind CSS v3**, **Safaricom Daraja M-Pesa STK Push**, and **dynamic QR ticketing**.

---

## Features

- **Public Showcase & Events**: Lake Victoria sunset boat cruises, Kit Mikayi rock climbing, Maasai Mara 3-day safaris, nature photography trails, and lodge recommendations.
- **Seat Booking & Reservations**: Atomic seat hold engine with 10-minute hold expiry and background cleanup worker.
- **Promo Code Engine**: Dynamic percentage and fixed-amount discounts with usage counters and event restrictions.
- **Safaricom Daraja M-Pesa Integration**: STK Push initiation, automated 3-second polling fallback, and idempotent callback handler at `/hooks/{secret}/stk`.
- **Anti-Counterfeit QR Ticketing**: Cryptographically randomized 24-byte base64url ticket codes rendered server-side as high-contrast PNG images (`/tickets/{ref}/{seat}/qr.png`).
- **Staff Scanner HUD**: Low-latency camera gate scanner (`/staff/scan`) with single-statement atomic check-ins, duplicate scan alerts, and attendee search.
- **Admin Management Portal**: Real-time KPI cards (active bookings, revenue, attendance rate), event publisher, payment reconciliation, and CSV guest list exports with formula injection protection.
- **Security & Privacy**: Argon2id password hashing, CSRF token validation on all mutations, rate limiting, and automated PII anonymization.

---

## Getting Started

### 1. Prerequisites
- Go 1.22+
- Docker & Docker Compose (or local PostgreSQL 16)
- Node.js & npm (for Tailwind compilation)

### 2. Start PostgreSQL
```bash
docker compose up -d
```
Runs PostgreSQL 16 on `localhost:5435` (database: `ksa`, user: `ksa_owner`, password: `ksa_dev_password`).

### 3. Run Migrations & Seed Data
```bash
# Run Goose migrations
go run ./cmd/migrate up

# Seed initial events, lodges, promos, staff, and admin accounts
go run ./cmd/seed
```

### 4. Build and Start Server
```bash
# Rebuild minified Tailwind CSS (when template classes change)
make css

# Build binary
go build -o bin/server ./cmd/web

# Run server
./bin/server
```
The server starts listening on `http://127.0.0.1:8080`.

---

## Administrator Setup (Production & CLI)

Production environments do not use seed passwords. To create or manage an administrator:

```bash
# Build the CLI
go build -o bin/ksa ./cmd/ksa

# Create an administrator (prompts for password securely with no echo)
./bin/ksa admin create --email admin@kisumusocialadventures.com --name "System Administrator"
```

To create an additional administrator when one already exists, pass the `--force` flag.

> [!NOTE]
> Demo seed data (`go run ./cmd/seed`) is strictly dev-only and will refuse to execute when `APP_ENV=production`.

---

## Automated Verification Tests

Run the full end-to-end flow test suite:
```bash
./test_flows.sh
```

Tests verified:
1. Member authentication & session persistence
2. Promo code verification (`ADVENTURE10` -> 10% off)
3. Seat reservation & atomic hold
4. M-Pesa STK Push checkout initiation
5. Daraja STK webhook callback & atomic ticket generation
6. Dynamic QR code PNG image endpoint (`/tickets/{ref}/{seat}/qr.png`)
7. Staff gate check-in & duplicate scan prevention
8. Admin dashboard metrics & sanitized guest list CSV export

---

## Project Structure

```
├── cmd/
│   ├── migrate/      # Database migration CLI runner
│   ├── seed/         # Demo data seeder
│   └── web/          # Main HTTP application server entrypoint
├── internal/
│   ├── admin/        # Admin portal handlers & CSV export
│   ├── auth/         # Argon2id, session tokens, Kenyan phone normalization
│   ├── booking/      # Seat hold engine, promo calculations, checkout
│   ├── config/       # Environment configuration loader
│   ├── db/           # Connection pooling & sqlc generated queries
│   ├── events/       # Public events & lodge showcase handlers
│   ├── gallery/      # Photo albums & photo viewer handlers
│   ├── httpx/        # Middleware (Request ID, CSRF, JSON logging, Rate limiting)
│   ├── jobs/         # Background cron workers (seat hold expiry, session cleanup)
│   ├── payments/     # Safaricom Daraja client & webhook listener
│   ├── support/      # FAQ, newsletter, automated payment issue matching
│   ├── tickets/      # QR ticket generator & staff camera scanner HUD
│   └── web/          # HTML templates, layouts, and compiled Tailwind CSS
├── migrations/       # Numbered Goose SQL migrations (0001 - 0008)
├── queries/          # Raw SQL queries for sqlc code generation
├── render.yaml       # Render Blueprint infrastructure specification
└── test_flows.sh     # End-to-end integration test runner
```

---

## Deploy to Render

The repository includes a ready-to-deploy [`render.yaml`](render.yaml) Blueprint that provisions both the **Go Web Service** and a **PostgreSQL 16 Database** on Render.

### 1-Click Blueprint Deployment:
1. Push this repository to your GitHub account (`rjeff-sudo/kisumu-social-adventurers`).
2. Log in to [dashboard.render.com](https://dashboard.render.com).
3. Click **New +** -> **Blueprint**.
4. Connect and select your `kisumu-social-adventurers` repository.
5. Render will detect `render.yaml` and configure:
   - **PostgreSQL Database** (`ksa-db`)
   - **Go Web Service** (`kisumu-social-adventurers`)
   - Environment variables including Daraja M-Pesa sandbox credentials.
6. Provide your `MPESA_CONSUMER_KEY` and `MPESA_CONSUMER_SECRET` under Environment Variables.
7. Click **Apply**. Render will automatically provision the database, run Goose migrations, seed initial data, and deploy your live app!

