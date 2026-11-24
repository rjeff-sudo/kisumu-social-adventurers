# Kisumu Social Adventures: Technical Requirements and Tech Stack

Nov 23, 2026 · @jeff

## 1. Architecture and stack decisions

KSA is one Go program that serves HTML pages and a small JSON API, talks to one PostgreSQL database, and calls Safaricom's Daraja API for M-Pesa. It runs on one Nairobi VPS behind Caddy. This keeps the system small enough for one developer to run, secure and fix, and uses the Go you are already learning at Zone01.

### 1.1 Stack summary

| Layer | Choice | Why | Rejected alternative and why |
| --- | --- | --- | --- |
| Language | Go, latest stable release at project start, pinned in `go.mod` | Your curriculum language; one static binary to deploy; strong standard library | Node.js: fine, but you would learn a second server language during the bootcamp |
| HTTP | Standard library `net/http` with the Go 1.22+ `ServeMux` (method and path patterns such as `GET /events/{slug}`) | No framework to learn or outgrow; fewer dependencies to patch | Gin, Echo, Chi: unnecessary for about 40 routes |
| Pages | Server-rendered with `html/template`, plus small vanilla JavaScript for the booking widget, lightbox, countdown and status polling | Search engines and WhatsApp previews need real HTML; fast on slow phones | A single-page app calling an API: heavier, worse for SEO, more to build |
| CSS | Tailwind CSS compiled by the standalone CLI into one minified static file | The prototype already uses Tailwind classes; no Node needed on the server; the CDN version must not ship to production | Tailwind CDN script: slow, blocked by strict CSP, not for production |
| Database | PostgreSQL, a currently supported major version, installed on the same VPS | Transactions, row locking, partial unique indexes and constraints that the booking logic depends on | MySQL: workable but weaker constraints; SQLite: simple but a poor fit for concurrent payment callbacks and the backup plan |
| DB access | `pgx` v5 driver with `sqlc` generating typed Go from SQL files | Plain SQL you can read and tune; compile-time checked | GORM: hides the SQL that must be exact for seat counting |
| Migrations | `goose` (or `golang-migrate`), plain SQL files in the repo | Repeatable schema on every environment | Hand-run SQL: error prone |
| Passwords | argon2id via `golang.org/x/crypto/argon2` | Current recommendation for password hashing | bcrypt is acceptable if argon2id tuning is a problem |
| Sessions | Random token in an HttpOnly cookie; its SHA-256 hash stored in a `sessions` table | Instant logout and bans; nothing sensitive in the cookie | JWT: harder to revoke, no benefit for a single site |
| Payments | Safaricom Daraja M-Pesa Express (STK Push) | The only M-Pesa API suited to a web checkout | Manual paybill and typing the code: slow and error prone (kept only as the admin fallback) |
| QR codes | `github.com/skip2/go-qrcode` (or a similar pure-Go library) generating PNG on the server | No JavaScript QR library needed for display | Client-side QR generation: harder to cache and email |
| Scanning | Browser camera with a small JavaScript QR reader library, on a staff-only page | No app to install | Native app: far more work |
| Images | Server-side resize with a Go imaging library; output JPEG; originals kept private | Keeps pages light; re-encoding strips location data | WebP in pure Go is decode-only, so WebP output would need libvips or `cwebp` later |
| Email | A transactional email provider over SMTP or HTTPS API (Brevo, Resend, Mailgun or similar) | Mail sent from your own VPS is likely to land in spam | Own mail server: not worth the deliverability work |
| SMS (optional) | Africa's Talking or Safaricom bulk SMS | Kenyan coverage and local billing | Skip in v1 if the client will not pay per message |
| Web server | Caddy | Automatic HTTPS certificates, HTTP/2 and HTTP/3, a 10-line config | Nginx plus certbot: more moving parts |
| CDN and DNS | Cloudflare free plan | DNS, caching of static files, basic DDoS protection | None needed beyond that |
| CI/CD | GitHub Actions building the binary and deploying over SSH | You already use GitHub (`rjeff-sudo`) | Manual copy: error prone |
| Monitoring | An uptime monitor, `journald` logs, error alerts by email or chat | Cheap and enough for one server | Full Prometheus and Grafana: too much for v1 |

### 1.2 System context

A diagram follows in the next block showing what talks to what.

&#91;embedded content: system context · 3 user groups, 1 server, 3 outside services\]

Members, staff and admins all use the same Go program. Safaricom sends payment results back to a secret URL on it, and the nightly backup leaves the server.

### 1.3 Design principles

- Money logic lives only on the server and never trusts the browser.
- Every state change that touches seats or money happens inside one database transaction.
- The database enforces the rules with constraints, so a bug in Go cannot oversell an event.
- Every external call (Safaricom, email, SMS) has a timeout, is retried safely, and its failure never blocks the user's page.
- The site works without JavaScript for everything except paying, scanning and the lightbox.

## 2. Backend design in Go

The code is organised by feature, with the database code generated by `sqlc` and handlers kept thin. Business rules live in service packages that can be tested without HTTP.

### 2.1 Repository layout

```text
ksa/
  cmd/
    web/main.go            # starts the HTTP server and background workers
    migrate/main.go        # optional wrapper to run migrations
  internal/
    config/                # reads environment variables, validates them at startup
    db/                    # pgx pool, transaction helper, sqlc output in db/gen
    httpx/                 # middleware, response helpers, error pages, request IDs
    auth/                  # register, login, sessions, password reset, rate limits
    events/                # listing, detail, admin CRUD
    booking/               # seat holds, booking creation, cancellation, expiry
    payments/              # Daraja client, STK push, callbacks, reconciliation
    tickets/               # ticket creation, QR images, check-in
    gallery/               # albums, photo upload and processing
    support/               # payment issue and contact forms
    notify/                # email and SMS senders, outbox worker
    admin/                 # admin pages and exports
    audit/                 # audit log writer
    jobs/                  # tickers: hold expiry, payment reconciliation, cleanup
    web/
      templates/           # html/template files
      static/              # compiled CSS, JS, fonts, logo, local images
  migrations/              # goose SQL files, numbered
  queries/                 # sqlc query files, one per feature
  sqlc.yaml
  deploy/                  # Caddyfile, systemd unit, backup script, GitHub Actions
  docs/                    # these six documents exported to Markdown
  Makefile
  go.mod
```

### 2.2 Request lifecycle

1. Caddy terminates HTTPS and forwards to the Go process on `127.0.0.1:8080`.
2. Middleware runs in this order: request ID, panic recovery, access log, security headers, compression, session loader, CSRF check, rate limiter for sensitive routes.
3. The handler validates input, calls a service, and renders a template or JSON.
4. Errors go through one function that logs details privately and shows the user a safe message with a request ID they can quote to support.

### 2.3 Configuration

All configuration comes from environment variables loaded from a file outside the repository (`/etc/ksa/ksa.env`, readable only by the service user). The program refuses to start if a required one is missing.

| Variable | Purpose |
| --- | --- |
| `APP_ENV` | `development`, `staging` or `production` |
| `APP_BASE_URL` | Public URL, used in emails and the M-Pesa callback |
| `HTTP_ADDR` | Listen address, default `127.0.0.1:8080` |
| `DATABASE_URL` | Postgres connection string |
| `SESSION_COOKIE_NAME`, `SESSION_IDLE_DAYS`, `SESSION_MAX_DAYS` | Session behaviour |
| `MPESA_ENV` | `sandbox` or `production` |
| `MPESA_CONSUMER_KEY`, `MPESA_CONSUMER_SECRET` | Daraja app credentials |
| `MPESA_SHORTCODE`, `MPESA_PASSKEY` | Business shortcode and Lipa na M-Pesa Online passkey |
| `MPESA_TXN_TYPE` | `CustomerPayBillOnline` or `CustomerBuyGoodsOnline` |
| `MPESA_CALLBACK_SECRET` | Random string placed in the callback URL path |
| `EMAIL_PROVIDER`, `EMAIL_API_KEY`, `EMAIL_FROM` | Transactional email |
| `SMS_PROVIDER`, `SMS_API_KEY`, `SMS_SENDER_ID` | Optional SMS |
| `UPLOAD_DIR` | Where gallery originals and processed photos are stored |
| `ADMIN_BOOTSTRAP_EMAIL` | First admin account, created once by a command |
| `LOG_LEVEL` | `debug`, `info`, `warn`, `error` |

Secrets never go in Git, in logs or in the front end. Development uses a separate `.env` that is listed in `.gitignore`.

### 2.4 Errors, logging and time

- Use `log/slog` with JSON output. Every line has a request ID, the user ID when known, the route and the duration.
- Never log passwords, session tokens, PINs, full phone numbers or the M-Pesa passkey. Log the last 3 digits of a phone number only.
- Store timestamps as `timestamptz` in UTC. Convert to East Africa Time only when rendering.
- Use `context.Context` with timeouts on every database query and every outbound HTTP call (5 seconds for Daraja, 10 seconds for email).
- Handle shutdown signals: stop accepting requests, finish in-flight ones, then stop the background workers.

### 2.5 Background workers

They run as goroutines inside the web process, each on a ticker, and use database locks so that a second copy of the program would not duplicate work.

| Job | Every | Does |
| --- | --- | --- |
| Hold expiry | 30 seconds | Finds `pending_payment` bookings past `expires_at`, sets them to `expired`, releases seats |
| Payment reconciliation | 30 seconds | For payments pending longer than 2 minutes, calls Daraja STK query and applies the result |
| Email and SMS outbox | 10 seconds | Sends queued notifications, retries with backoff, gives up after 5 attempts |
| Event reminders | 15 minutes | Queues 24-hour reminders (phase 2) |
| Cleanup | daily at 03:00 EAT | Deletes expired sessions and used or expired auth tokens older than 30 days, trims callback logs per retention rules |
| Database backup check | daily | Confirms the last backup file exists and is recent; alerts if not |

## 3. Front end: from prototype to production

The prototype is one HTML file with a JavaScript "application engine" that fakes data, payments, QR codes and the admin area in the browser. For production the look is kept and the logic moves to the server.

### 3.1 What changes

| Prototype | Production |
| --- | --- |
| One `.html` file with every page inside it and JS switching views | One Go template per page, each with its own URL |
| Tailwind loaded from the CDN at runtime | Tailwind CLI builds `app.css` once; only the classes used are shipped |
| Event, lodge and album data hard-coded in JS arrays | Read from Postgres and rendered into HTML |
| Login, booking and payment simulated in the browser | Real forms posting to the server; the server decides |
| Font Awesome loaded as a script tag | Self-hosted icon set or inline SVG icons, to allow a strict Content Security Policy |
| Images in the same folder with `imagePos` crop values in JS | Stored per photo with a focal point saved in the database; served as resized files |
| Hero video file loaded by the page | Same behaviour, but with `preload="metadata"`, a poster image, no audio, and skipped when the visitor has Data Saver or reduced motion on |
| Admin and QR demo in the page | Separate admin templates behind the role check; real QR from the server |

### 3.2 Pages and templates

There is one `base.html` containing the head, header, footer and flash messages; each page extends it. Shared partials: `event_card`, `album_grid`, `seat_picker`, `status_badge`, `form_field`, `empty_state`, `pagination`.

| URL | Template | Auth |
| --- | --- | --- |
| `/` | `home.html` | public |
| `/events` | `events.html` | public |
| `/events/{slug}` | `event_detail.html` | public |
| `/trips-and-lodges` | `trips_lodges.html` | public |
| `/gallery` | `gallery.html` | public |
| `/gallery/{slug}` | `album.html` | public |
| `/support` | `support.html` | public |
| `/about`, `/terms`, `/privacy` | `page.html` | public |
| `/register`, `/login`, `/forgot-password`, `/reset-password/{token}` | auth templates | public only |
| `/account`, `/account/bookings`, `/account/bookings/{ref}` | account templates | member |
| `/book/{slug}`, `/pay/{ref}` | booking and payment templates | member |
| `/tickets/{ref}` | `ticket.html` | member who owns it |
| `/staff/scan` | `scan.html` | staff or admin |
| `/admin/...` | admin templates | admin |

The complete route list with methods is in the Application Flow (document 4).

### 3.3 JavaScript

Plain ES modules, no build step and no framework. Each file does one job and every page works for reading without it.

| File | Job |
| --- | --- |
| `seatpicker.js` | Plus and minus seat buttons, live total, enforces 1 to 5 before the form posts |
| `pay.js` | Starts the payment, shows the waiting screen, polls status every 3 seconds, shows the hold countdown from a server-supplied expiry time |
| `lightbox.js` | Gallery viewer with keyboard and swipe |
| `filters.js` | Event type filter and search with URL updates |
| `scan.js` | Camera QR reading and result display on the staff page |
| `admin-upload.js` | Multi-file photo upload with progress |
| `toast.js` | Small success and error messages |

### 3.4 Assets and caching

- Static files get a hash in the file name (`app.3f9c1a.css`) and are served with `Cache-Control: public, max-age=31536000, immutable`.
- HTML pages are served with `no-cache` for logged-in pages and a short cache for public pages only if Cloudflare is set to respect it.
- Photos are produced in three widths (400, 800 and 1600 pixels) and shown with `srcset` and `loading="lazy"`.
- The logo is a PNG with a transparent background (already cut out from the checkerboard version); provide an SVG later.
- Fonts are self-hosted WOFF2 files with `font-display: swap`, instead of loading from Google at runtime, so that the Content Security Policy can stay tight and visitors' fonts are not fetched from a third party.

### 3.5 Content Security Policy

Start strict and loosen only where needed. A starting point for the response header:

```text
Content-Security-Policy: default-src 'self'; img-src 'self' data:; media-src 'self'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'
```

If the client embeds a map or a video later, add that one origin explicitly. Also send `X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin`, and `Strict-Transport-Security` once HTTPS is confirmed.

### 3.6 SEO and sharing

- Each public page has its own `<title>`, meta description, canonical URL and Open Graph and Twitter images.
- Event pages include `schema.org/Event` structured data (name, start date, location, offers with price in KES).
- `sitemap.xml` is generated from published events, albums and static pages; `robots.txt` blocks `/admin`, `/account`, `/book`, `/pay`, `/tickets` and `/staff`.
- Past events stay indexed with their photos; cancelled events return a normal page that says so.

## 4. Authentication, sessions and access control

### 4.1 Registration

1. The form posts `full_name`, `email`, `phone`, `password`, `confirm_password` and a hidden honeypot field.
2. The server trims and validates: name 2 to 80 characters; email syntax and a maximum of 254 characters, stored lowercase; phone normalised to `2547XXXXXXXX` or `2541XXXXXXXX`; password 8 to 128 characters and not in the common-password list.
3. The password is hashed with argon2id (a random 16-byte salt, parameters tuned so one hash takes roughly 50 to 100 ms on the VPS, and the parameters stored in the hash string so they can be raised later).
4. The user row is inserted. A unique violation on email or phone returns a field error without revealing which accounts exist beyond what the form already needs.
5. A session is created and a verification email is queued.

Phone normalisation rules, applied before validation and before every comparison:

| Input | Stored as |
| --- | --- |
| `0712345678` | `254712345678` |
| `+254712345678` | `254712345678` |
| `254712345678` | `254712345678` |
| `0112345678` (Safaricom 01x range) | `254112345678` |
| `712345678` | `254712345678` |
| anything with letters, or the wrong length | rejected |

Only numbers that M-Pesa can charge (Safaricom) work for payment. The registration phone may be on another network, but the payment form warns if the chosen number does not look like a Safaricom number. A prefix list is hard to keep correct, so the server does not hard-reject on it; Daraja's own response is the authority.

### 4.2 Sessions

| Property | Value |
| --- | --- |
| Token | 32 random bytes from `crypto/rand`, base64url encoded |
| Stored | SHA-256 of the token in `sessions.token_hash`; the raw token exists only in the cookie |
| Cookie | `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`, name from config (use the `__Host-` prefix in production) |
| Lifetime | Idle 30 days, absolute 90 days for members; admin and staff 12 hours idle |
| Rotation | A new token on login, password change and role change; the old one is revoked |
| Logout | Sets `revoked_at` and clears the cookie |
| Metadata | IP address and user agent saved for the "your devices" list (phase 2) |

### 4.3 Password reset and email verification

- A reset request always responds "If that email exists we have sent a link", whether or not it exists, to avoid revealing accounts.
- The token is 32 random bytes; only its hash is stored in `auth_tokens` with `purpose`, `expires_at` (60 minutes for reset, 7 days for verification) and `used_at`.
- Using a token sets `used_at` in the same transaction as the change, so it works once.
- After a password reset every session of that user is revoked.

### 4.4 Rate limiting and lockout

| Route | Limit | Response |
| --- | --- | --- |
| `POST /login` | 5 failures per account and 20 per IP in 15 minutes | 429 with retry time |
| `POST /register` | 10 per IP per hour | 429 |
| `POST /forgot-password` | 3 per email and 10 per IP per hour | Same neutral message |
| `POST /support/...` | 5 per IP per hour | 429 |
| `POST /pay/...` (start payment) | 5 per booking and 10 per user per 15 minutes | 429, protects the member from repeated prompts |
| Admin routes | 120 per minute per user | 429 |

Counters are kept in a small database table or in memory with a periodic flush. In-memory is fine while there is one server process.

### 4.5 Authorization

- A middleware chain per route group sets the minimum role: `public`, `member`, `staff`, `admin`.
- Ownership checks happen in the service layer, not only in the route: a member can read booking `KSA-ABC123` only if `bookings.user_id` equals their ID. A guess at another reference returns 404, not 403.
- Staff can scan only for events they are assigned to (an `event_staff` table in the schema).
- All admin actions write a row to `audit_log` with actor, action, target and a JSON before and after.

### 4.6 CSRF and browser protections

- Every state-changing request is a `POST`, `PUT`, `PATCH` or `DELETE`; `GET` never changes data.
- Forms include a per-session CSRF token; the server also checks the `Origin` or `Sec-Fetch-Site` header and rejects cross-site requests.
- The M-Pesa callback route is exempt from CSRF (Safaricom is not a browser) and is protected as described in section 5.
- Output encoding is handled by `html/template`; the code never builds HTML from strings.
- Uploaded files are never served from a path that can be executed, and are checked by decoding the image, not by trusting the file name or type.

### 4.7 Admin account safety

- The first admin is created by a command line step using `ADMIN_BOOTSTRAP_EMAIL`; there is no public way to become an admin.
- Admins use a longer password rule (12 characters minimum).
- Phase 2: time-based one-time codes (TOTP) for admin login.

## 5. M-Pesa payments with Daraja

The site uses M-Pesa Express (STK Push): the server asks Safaricom to show a PIN prompt on the member's phone, and Safaricom later posts the result to a callback URL on our server. The field details below were taken from a third-party 2026 guide ([paybillke.com](https://paybillke.com/guides/mpesa-stk-push-integration-2026)), not from Safaricom's own portal, which needs a login. Treat them as the working spec and confirm every one in the Daraja sandbox before relying on it.

### 5.1 Environments

| Item | Sandbox | Production |
| --- | --- | --- |
| Host | `sandbox.safaricom.co.ke` | `api.safaricom.co.ke` |
| STK Push path | `/mpesa/stkpush/v1/processrequest` | same path |
| STK Query path | `/mpesa/stkpushquery/v1/query` | same path |
| OAuth token | Consumer key and secret exchanged for a bearer token; cache it for about an hour and refresh before expiry | same, with production credentials |
| Shortcode and passkey | Test values shown in the Daraja portal for your sandbox app | The client's own paybill or till and the passkey Safaricom issues for it |
| Money | Simulated | Real |

The OAuth path was not stated in the guide I read; copy it from the portal's API documentation when building.

### 5.2 STK Push request

| Field | Value and rule |
| --- | --- |
| `BusinessShortCode` | The paybill (5 to 6 digits) or till number (5 to 7 digits) |
| `Password` | Base64 of `BusinessShortCode + Passkey + Timestamp`, regenerated for every request |
| `Timestamp` | `yyyyMMddHHmmss`, in the same value used to build the password |
| `TransactionType` | `CustomerPayBillOnline` for a paybill; `CustomerBuyGoodsOnline` for a till |
| `Amount` | Whole shillings as an integer, taken from the booking total, never from the browser |
| `PartyA` and `PhoneNumber` | The paying phone, `2547XXXXXXXX` or `2541XXXXXXXX`, no plus, no leading zero |
| `PartyB` | Same as the shortcode for a paybill; for a till, the till number as Safaricom instructs |
| `CallBackURL` | HTTPS URL on our server (section 5.4) |
| `AccountReference` | The booking reference, 12 characters at most (`KSA-` plus 6 fits exactly 10) |
| `TransactionDesc` | A short note, 13 characters at most, for example `KSA ticket` |

The response contains `MerchantRequestID`, `CheckoutRequestID`, `ResponseCode` and `CustomerMessage`. A `ResponseCode` of `0` means the request was accepted for processing, not that the customer paid. Save `CheckoutRequestID` on the payment row before replying to the user.

Go structure for the request, so the types are explicit:

```go
type STKPushRequest struct {
    BusinessShortCode string `json:"BusinessShortCode"`
    Password          string `json:"Password"`
    Timestamp         string `json:"Timestamp"`
    TransactionType   string `json:"TransactionType"`
    Amount            int    `json:"Amount"`
    PartyA            string `json:"PartyA"`
    PartyB            string `json:"PartyB"`
    PhoneNumber       string `json:"PhoneNumber"`
    CallBackURL       string `json:"CallBackURL"`
    AccountReference  string `json:"AccountReference"`
    TransactionDesc   string `json:"TransactionDesc"`
}
```

### 5.3 Callback body and result codes

Safaricom posts JSON with a top-level `Body.stkCallback` object holding `MerchantRequestID`, `CheckoutRequestID`, `ResultCode` and `ResultDesc`. On success it also has `CallbackMetadata.Item`, a list of name and value pairs including `Amount`, `MpesaReceiptNumber`, `TransactionDate` and `PhoneNumber`. On failure the metadata is absent. Parse the items by name, never by position, because their order and count can change.

The guide says to answer the callback with HTTP 200 and the body `{"ResultCode": 0, "ResultDesc": "Accepted"}`; an empty body may trigger retries.

| ResultCode | Meaning (as reported by the guide) | What the member sees | Booking effect |
| --- | --- | --- | --- |
| 0 | Success | Payment received | Confirm and issue tickets |
| 1 | Insufficient funds | "Not enough M-Pesa balance" | Stay pending; retry allowed |
| 1001 | Wrong PIN (also seen as 2001 in some docs) | "Wrong PIN, try again" | Stay pending; retry allowed |
| 1019 | Transaction expired | "The request expired" | Stay pending; retry allowed |
| 1032 | Cancelled by user | "You cancelled the payment" | Stay pending; retry allowed |
| 1037 | Timeout, phone unreachable | "We could not reach your phone" | Stay pending; retry allowed |
| 2001 | Wrong initiator information | "Payment could not start" | Log for the developer; stay pending |
| 2006 | Duplicate detected (same request within about 60 seconds) | "Wait a minute then retry" | Stay pending |
| any other | Unknown | "Payment failed, no money was taken" only if confirmed by query; otherwise "We are checking" | Run the status query before deciding |

The guide lists wrong PIN under 1001 while other sources use 2001. The code must therefore never depend on one number: treat `0` as success, treat every other code as not paid, show a friendly message for codes you know, and a neutral message for the rest. The STK prompt on the phone stays open for roughly 90 seconds according to the same guide.

### 5.4 Callback URL and its protection

- Use a long random path segment from `MPESA_CALLBACK_SECRET`, for example `https://example.co.ke/hooks/<48 random characters>/stk`. Avoid the words `mpesa` or `safaricom` in the path, as reports say Daraja can reject callback URLs that contain them; confirm in the sandbox.
- Safaricom does not sign callbacks, so the secret path is not enough on its own. Before issuing tickets the server confirms the outcome with the STK Query endpoint, or checks that the `CheckoutRequestID` exists in our `payments` table, has an amount equal to the callback amount, and is still `pending`.
- Optionally allow only Safaricom's published source IP addresses at Caddy. Do not rely on this alone and do not hard-code addresses from a blog; take the list from Safaricom and keep it in config.
- The route accepts `POST` only, limits the body size to 64 KB, and always stores the raw body in `mpesa_callbacks` before parsing.
- It must answer fast. Do the work in a transaction, reply 200, and send emails afterwards through the outbox.

### 5.5 Idempotency and state changes

The callback handler follows these steps in one transaction:

1. Insert the raw payload into `mpesa_callbacks`.
2. Look up the payment by `checkout_request_id` with `FOR UPDATE`. If it does not exist, log and answer 200.
3. If the payment is already `succeeded` or `failed`, stop. The callback was a duplicate.
4. If `ResultCode` is `0`: check the amount equals `payments.amount_kes`; if not, set the payment to `flagged` and notify the admin. If it matches, store the receipt, set the payment to `succeeded`, lock the booking, and confirm it if it is still `pending_payment`.
5. If the booking had already expired: try to re-take the seats with the atomic update. If that works, confirm; if not, set the payment to `succeeded` and the booking to `needs_refund` so that the admin sees it (see PAY-9).
6. Create one ticket per seat.
7. Insert the notification rows into the outbox.
8. Commit, then reply `200`.

The unique index on `payments.mpesa_receipt` is the last line of defence against a receipt being used twice.

### 5.6 Reconciliation

- Every 30 seconds the job selects payments in `pending` older than 2 minutes and queries Daraja. A final answer is processed exactly like a callback. A still-processing answer is left alone and retried; give up and mark `timeout` after 10 minutes.
- Each night, an admin report lists successful payments without a confirmed booking, confirmed bookings without a successful payment (there must be none), and amounts that differ.
- The admin can compare against the client's M-Pesa statement (CSV) monthly. A CSV import for this is phase 2.

### 5.7 Go-live checklist for M-Pesa

- [ ] The client owns a paybill or till and can show the registration documents.
- [ ] A Daraja developer account exists, with a sandbox app and keys.
- [ ] The full flow passes in the sandbox: success, cancel, timeout, wrong amount, duplicate callback, late callback.
- [ ] Safaricom's go-live process is started with the client's details and the production callback URL.
- [ ] The production consumer key, secret, shortcode and passkey are placed in `/etc/ksa/ksa.env` by the developer, never sent in chat or email.
- [ ] A real payment of the smallest event price is made from a staff phone and refunded by hand to test the whole chain.
- [ ] The nightly reconciliation report has run once and is clean.
- [ ] Alerting is on for failed STK requests and callback errors.

## 6. Notifications, files, QR tickets and check-in

### 6.1 Notification outbox

No email or SMS is sent inside a web request. The request inserts a row into `notifications` in the same transaction as the change that caused it, and a worker sends it. This means a booking is never lost because the mail provider was down, and the user never waits for the mail provider.

| Field | Meaning |
| --- | --- |
| `kind` | `welcome`, `verify_email`, `password_reset`, `booking_confirmed`, `payment_failed`, `booking_cancelled`, `refund_recorded`, `event_cancelled`, `event_changed`, `event_reminder`, `payment_issue_received` |
| `channel` | `email` or `sms` |
| `to_address` | Email or phone number at the time of sending |
| `payload` | JSON with the values the template needs |
| `status` | `queued`, `sent`, `failed`, `gave_up` |
| `attempts`, `next_attempt_at`, `last_error` | Retry control with growing delays (1, 5, 15, 60 minutes) |

Email templates are plain HTML plus a text version, with the logo, the event details and one clear button. Subjects are short and specific, for example `Your tickets for Lake Victoria Sunset Cruise (KSA-7K3M9P)`. Set up SPF, DKIM and DMARC on the domain for whichever provider is chosen, or mail will land in spam.

### 6.2 Photo and file storage

| Item | Rule |
| --- | --- |
| Location | `UPLOAD_DIR` on the VPS disk, outside the web root, in v1; moved to object storage (Cloudflare R2 or Backblaze B2) if the disk fills |
| Accepted types | JPEG, PNG, WebP, up to 10 MB each, up to 30 files per upload |
| Processing | Decode the image (rejects anything that is not really an image), fix orientation, remove metadata including GPS, resize to 400, 800 and 1600 pixels wide, save as JPEG at quality about 82 |
| Names | Random IDs, never the original file name |
| Originals | Kept in a private folder for re-processing, not served |
| Serving | Caddy serves processed files with long cache headers |
| Deleting | Removes the database row and all processed files |
| Space | A photo set of 400 images at about 300 KB across three sizes is well under 1 GB; check disk use monthly |

The last row is an estimate. Check real sizes after the first album is uploaded.

### 6.3 QR tickets

- Each ticket has a `code` of 24 random bytes encoded as base32 or base64url (about 192 bits), unique in the database.
- The QR image encodes `KSA1:` followed by the code. The prefix lets the scanner reject QR codes from other apps quickly and lets us change the format later.
- The code carries no personal data. The scanner asks the server what it means.
- QR PNGs are generated on request at a size that scans from a phone screen and are not stored.
- A ticket page shows the QR, event name, date and time, place, holder name, seat number (for example 2 of 3), the booking reference and the M-Pesa receipt number.
- Download as image uses the same PNG on a plain card layout. PDF is phase 2.

### 6.4 Check-in

1. Staff open `/staff/scan`, pick the event, and allow camera access.
2. The browser reads a QR code and posts the code and event ID to `POST /staff/checkin`.
3. In one statement the server does:

```sql
UPDATE tickets t
SET checked_in_at = now(), checked_in_by = $3
FROM bookings b
WHERE t.code = $1
  AND t.booking_id = b.id
  AND b.event_id = $2
  AND b.status = 'confirmed'
  AND t.checked_in_at IS NULL
RETURNING t.id;
```

4. One row returned means valid: show green with the holder's name and seat. Zero rows means the server runs a second lookup to explain why: already used (show the time and who scanned), wrong event, booking not confirmed, or unknown code.
5. Because the update is a single statement, two people scanning the same ticket at the same moment get one success and one "already used".
6. If the connection drops, the page shows a clear "No connection" message and does not claim success. Offline scanning is phase 2.

### 6.5 Exports

CSV exports (guest list, bookings, payments) are generated on demand, include only the columns the admin needs, escape formulas in cells that start with `=`, `+`, `-` or `@`, and are logged in the audit log.

## 7. Hosting, deployment, backups and monitoring

### 7.1 Where it runs and what it costs

One VPS in Nairobi hosts the Go program, Postgres and Caddy, because a Kenyan server gives members the lowest delay and local billing in shillings. Cloudflare sits in front for DNS and caching.

| Item | Choice | Cost (KES) | Source and date |
| --- | --- | --- | --- |
| VPS | Truehost Kenya Cloud VPS 1 to start; VPS 2 if load needs it | 1,400 per month for VPS 1; 2,800 per month for VPS 2 | Checked earlier in this project; confirm on the provider's pricing page before ordering |
| Domain `.co.ke` | Registered with a Kenyan registrar in the client's name | Truehost lists first-year promo 299, standard 999 and renewal 1,500 per year | [truehost.co.ke/domain-registration](https://truehost.co.ke/domain-registration/), fetched 23 Nov 2026 |
| Domain price trend | Renewals of third-level `.ke` names were reported to rise to between about 1,400 and 4,200 per year from 1 Feb 2025 | varies by extension and registrar | [Techweez](https://techweez.com/2025/01/27/kenyan-domains-price-increase/); the article says KENIC gave no official explanation |
| DNS, CDN, DDoS basics | Cloudflare free plan | 0 | Provider's plan page; confirm limits |
| Backups storage | Backblaze B2 or Cloudflare R2 | A few shillings a month at this size | Confirm current rates |
| Transactional email | A provider with a free tier | 0 at launch volumes, to confirm | Check the chosen provider's limits |
| SMS (optional) | Per message | Quote needed | Africa's Talking or Safaricom |
| Safaricom M-Pesa fees | Charged to the client's till or paybill by Safaricom per its tariff | Not part of hosting | Client's agreement with Safaricom |

Yearly hosting and domain for the base set-up: 12 x 1,400 = 16,800 for the VPS plus about 1,500 for the domain renewal, so roughly 18,300 per year. That is more than the whole build price discussed with the client (around 10,000 to 13,000). The quote must therefore say plainly who pays for hosting and the domain each year, or hosting becomes the developer's loss. See the Implementation Plan, section 4.

### 7.2 Server hardening checklist

- [ ] Ubuntu LTS (a supported release), fully updated; automatic security updates on.
- [ ] A normal user with sudo; root login over SSH disabled; password login disabled; SSH keys only.
- [ ] Firewall (`ufw`) allows 22 (preferably restricted to known IPs), 80 and 443 only. Postgres listens on `127.0.0.1` and is never opened to the internet.
- [ ] `fail2ban` for SSH.
- [ ] A dedicated system user `ksa` runs the app and owns `/var/lib/ksa/uploads`; it has no shell and no sudo.
- [ ] A dedicated database role `ksa_app` with rights on its own database only; migrations run with a separate `ksa_migrate` role.
- [ ] Time sync on (`systemd-timesyncd` or chrony).
- [ ] Swap file of 1 GB if the VPS has little RAM, to survive spikes.
- [ ] Cloudflare set to Full (strict) SSL once the origin certificate works; origin only accepts Cloudflare IPs for 80 and 443 if that is practical.

### 7.3 Service definition

A `systemd` unit keeps the program running and restarts it if it crashes:

```ini
[Unit]
Description=Kisumu Social Adventures web
After=network.target postgresql.service

[Service]
User=ksa
Group=ksa
EnvironmentFile=/etc/ksa/ksa.env
ExecStart=/opt/ksa/ksa-web
WorkingDirectory=/opt/ksa
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ReadWritePaths=/var/lib/ksa
ProtectHome=true

[Install]
WantedBy=multi-user.target
```

A starting Caddy configuration, with the domain replaced by the real one:

```text
kisumusocialadventurers.co.ke, www.kisumusocialadventurers.co.ke {
    encode zstd gzip
    @www host www.kisumusocialadventurers.co.ke
    redir @www https://kisumusocialadventurers.co.ke{uri} permanent

    handle_path /media/* {
        root * /var/lib/ksa/uploads/public
        header Cache-Control "public, max-age=31536000, immutable"
        file_server
    }

    reverse_proxy 127.0.0.1:8080

    log {
        output file /var/log/caddy/ksa.log
    }
}
```

### 7.4 Environments

| Environment | Purpose | Where | M-Pesa |
| --- | --- | --- | --- |
| Development | Your laptop | `localhost:8080`, local Postgres | Sandbox, using a tunnel (such as ngrok or Cloudflare Tunnel) so Safaricom can reach the callback |
| Staging | Client review and testing | `staging.` subdomain on the same VPS, its own database and env file, behind basic authentication and `noindex` | Sandbox |
| Production | The live site | The main domain | Live |

Staging data is fake. Never copy production member data to staging or to a laptop.

### 7.5 Deployment

A GitHub Actions workflow runs on every push to `main`:

1. Run `go vet`, `staticcheck` and all tests against a Postgres service container.
2. Build the Tailwind CSS and the Go binary for Linux.
3. Copy the binary, templates and static files to the server over SSH using a deploy-only key, into a new release directory.
4. Run pending migrations.
5. Switch a `current` symlink and restart the service; check `GET /healthz`; if it fails, switch back to the previous release automatically.

The deploy key can run only a fixed deploy script, not arbitrary commands. Secrets used by the workflow are stored in GitHub encrypted secrets. Migrations are written so that the previous release still works with the new schema (add columns first, remove later).

### 7.6 Backups and restore

| Item | Rule |
| --- | --- |
| Database | `pg_dump` in custom format every night at 02:00 EAT, compressed and encrypted, copied to B2 or R2 |
| Photos | `rclone sync` of the uploads folder nightly to the same bucket |
| Retention | 14 daily copies plus 8 weekly copies (adjust to cost) |
| Where | Off the server and preferably in another provider's account |
| Alerts | The backup script emails or messages on failure and the check job alerts if the newest file is older than 26 hours |
| Restore drill | Before launch, and then monthly: restore the latest dump into a scratch database and run a row-count check |
| Point-in-time recovery | Not in v1; add WAL archiving if the client needs minute-level recovery |

A backup that has never been restored is not a backup. The restore drill is part of the launch checklist.

### 7.7 Monitoring and alerts

- An external uptime check hits `https://<domain>/healthz` every minute and alerts by email or phone.
- `GET /healthz` returns 200 only if the app can reach the database. A separate `/readyz` is not needed in v1.
- Errors at `error` log level, payment failures and callback parsing failures trigger an alert, with a rate limit so one bug does not send 500 messages.
- Disk, memory and CPU are checked by a small agent or a cron script that alerts above 80 percent disk or 90 percent memory.
- Logs go to `journald` and Caddy's file with rotation; keep 30 days.
- A weekly 10-minute manual look at the admin payment-flag list, the log of errors and the disk use.

## 8. Security, data protection, testing and maintenance

### 8.1 Security requirements

| Risk | Control |
| --- | --- |
| SQL injection | Only parameterised queries through `sqlc` and `pgx`; no string-built SQL |
| Cross-site scripting | `html/template` escaping, strict Content Security Policy, no inline scripts, user text never marked as safe HTML |
| Cross-site request forgery | CSRF tokens, `SameSite=Lax`, Origin checks |
| Broken access control | Role middleware plus ownership checks in services; automated tests for every admin and member route with the wrong role |
| Credential attacks | argon2id, rate limits, neutral error messages, no password hints |
| Session theft | HttpOnly and Secure cookies, hashed tokens, rotation on login and role change, short admin sessions |
| Forged payment callbacks | Secret path, amount and ID checks, STK Query confirmation, idempotent handling |
| Double spending seats | Atomic `UPDATE ... WHERE seats_held + n <= capacity`, check constraints, concurrency tests |
| File upload abuse | Decode and re-encode, size limits, random names, no execution, stored outside web root |
| Information leaks | Generic error pages, no stack traces, request IDs for support, no secrets in logs |
| Enumeration | Same message for unknown email and wrong password; 404 for other people's bookings |
| Dependency flaws | `govulncheck` in CI, monthly dependency update, pinned versions |
| Server compromise | SSH keys only, firewall, least-privilege users, automatic security updates, off-server backups |
| Spam forms | Honeypot, rate limit, server-side validation |
| Clickjacking | `frame-ancestors 'none'` |
| Lost admin device | Admin sessions can be revoked from the database; phase 2 adds one-time codes |

### 8.2 Kenya Data Protection Act, 2019

The site collects personal data (names, emails, phone numbers, M-Pesa receipt numbers, photos of people), so the club is a data controller and the developer, if hosting and maintaining it, is a data processor. This section lists what the build must support. It is not legal advice; the client should have a lawyer or the ODPC guidance checked before launch.

| Requirement | What the site does |
| --- | --- |
| Lawful purpose and minimum data | Collect only name, email, phone, password hash and booking data; no ID numbers, dates of birth or location tracking |
| Notice | A Privacy page says what is collected, why, how long it is kept, who receives it (the hosting provider, the email provider, Safaricom) and how to ask for access or deletion |
| Consent where needed | A checkbox on registration to accept the Terms and Privacy page, stored with a timestamp; marketing messages only with a separate opt-in |
| Access and correction | Members edit their details in the profile; a request form handles the rest |
| Deletion | Account deletion request flow (AUTH-12); records the law requires are kept but anonymised |
| Security | Section 8.1 |
| Breach handling | A written one-page plan: who decides, how members are told, and who contacts the ODPC. The Act sets a short deadline for reporting to the Commissioner (72 hours as I understand it); confirm the current wording |
| Registration with the ODPC | The ODPC's guidance exempts small entities with annual turnover under KES 5 million and fewer than 10 employees, but not entities in certain listed sectors, and the list includes hospitality. Whether a social and travel club falls under it is for the client to confirm; registration costs KES 4,000 for small entities and renews every two years, per the [ODPC guidance note](https://www.odpc.go.ke/wp-content/uploads/2024/02/ODPC-Guidance-Note-on-Registration-of-Data-Controllers-and-Data-Processors.pdf), fetched 23 Nov 2026 |
| Photos of people | Written consent or a clear notice at events; a removal route on the Support page (GAL-6) |
| Cross-border transfer | Hosting is in Kenya; the email provider and Cloudflare are outside, which the Privacy page must state |

### 8.3 Data inventory

| Data | Where | Why | Kept for |
| --- | --- | --- | --- |
| Name, email, phone | `users` | Account and booking | Until deletion, then anonymised |
| Password hash | `users` | Login | Until changed or deleted |
| IP address and user agent | `sessions` | Security | 30 days after the session ends |
| Booking, ticket | `bookings`, `tickets` | Service and disputes | 7 years proposed (client to confirm) |
| Payment and M-Pesa receipt, raw callback | `payments`, `mpesa_callbacks` | Reconciliation and disputes | 7 years proposed; raw callbacks trimmed to key fields after 1 year |
| Support messages | `payment_issues`, `support_messages` | Help | 2 years |
| Photos | Uploads folder, `photos` | Gallery | Until the admin removes them |
| Audit log | `audit_log` | Accountability | 2 years |

### 8.4 Testing strategy

| Level | What | Tooling |
| --- | --- | --- |
| Unit | Phone normalisation, price and total maths, reference generator, hold expiry logic, callback parsing | `go test` |
| Integration | Every query and transaction against a real Postgres in CI, migrations from empty and from the previous version | `go test` with a Postgres service |
| Concurrency | 50 goroutines booking the last 5 seats: total sold equals capacity exactly; two scans of one ticket yield one success | `go test -race` plus a scripted run |
| Payment cases | Success, user cancel, wrong PIN, timeout, wrong amount, duplicate callback, out-of-order callback, callback for unknown ID, callback after hold expiry with seats free, and with seats gone, STK query disagreeing with callback | Fake Daraja server in tests |
| Access control | A table of routes and roles with expected status codes | Table-driven tests |
| Security | `govulncheck`, a header check, a manual pass through the OWASP Top 10 list, and cookie flag checks | CI plus manual |
| End to end | Register, book, pay in sandbox, get ticket, scan, cancel, refund record | Playwright against staging |
| Load | 200 concurrent readers and 30 simultaneous bookings on the VPS | `k6` or `hey` |
| Accessibility | Keyboard walk-through and an automated scan of each page | Lighthouse, axe |
| Real device | Android Chrome on a mid-range phone, Safari on iPhone, a slow 3G profile | Manual |
| Restore drill | Backup restored into a scratch database | Script plus manual check |

Target: every business rule in the PRD section 5 has at least one automated test. Coverage numbers are less important than that mapping.

### 8.5 Versions, dependencies and quality

- Pin the Go version in `go.mod` and the toolchain in CI; update on a schedule, not casually.
- Keep third-party packages few: `pgx`, `sqlc` (build time), `goose`, `x/crypto`, a QR library, an imaging library, and an email client. Each addition needs a reason.
- Run `gofmt`, `go vet` and `staticcheck` in CI; the build fails on any warning.
- Commit messages follow a simple convention (`feat:`, `fix:`, `docs:`); each change goes through a pull request, even working alone, so there is a history of decisions.
- The README explains how to run, test, migrate and deploy in under 10 commands.

### 8.6 Open technical decisions

| Decision | Options | Recommendation | Needed by |
| --- | --- | --- | --- |
| Email provider | Brevo, Resend, Mailgun, SES | Pick the one whose free tier covers the expected volume and who can authenticate the domain easily | Before beta |
| SMS in v1 | Yes or no | No, unless the client pays per message | Before beta |
| `sessions` store | Postgres table (as designed) | Keep Postgres; add Redis only if load demands | Now |
| Storage for photos | VPS disk, R2, B2 | VPS disk first; revisit at 70 percent disk use | After launch |
| Seat model | A counter on events (as designed) | Keep; per-seat records only if assigned seating is requested | Now |
| Booking holder names | Booker only, or a name per seat | Booker only in v1 | Before beta |
