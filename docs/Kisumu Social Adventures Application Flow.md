# Kisumu Social Adventures: Application Flow

Nov 23, 2026 · @jeff

## 1. Sitemap, routes and access rules

This is the complete list of pages and server endpoints. Pages return HTML; endpoints marked JSON return data for the small scripts. "CSRF" means the request needs the form token. Access levels: public, guest (only when logged out), member, staff, admin. A route that needs a role the caller lacks returns 302 to login when logged out, 403 when logged in with the wrong role, and 404 when the record belongs to someone else.

### 1.1 Public pages and system routes

| Method | Path | Purpose | Access |
| --- | --- | --- | --- |
| GET | `/` | Home | public |
| GET | `/events` | Events list; `?show=past`, `?q=`, `?category=`, `?month=`, `?page=` | public |
| GET | `/events/{slug}` | Event detail | public (draft events 404) |
| GET | `/trips-and-lodges` | Trips and lodges | public |
| GET | `/gallery` | All albums | public |
| GET | `/gallery/{slug}` | One album | public |
| GET | `/support` | FAQ and payment issue form | public |
| POST | `/support/payment-issue` | Submit a payment issue report | public, CSRF, rate limited |
| POST | `/newsletter` | Newsletter sign-up | public, CSRF, rate limited |
| GET | `/about`, `/terms`, `/privacy` | Static pages | public |
| GET | `/sitemap.xml`, `/robots.txt` | SEO files | public |
| GET | `/healthz` | Health check, 200 when the database answers | public |
| GET | `/media/*` | Processed photos, served by Caddy | public |
| any | anything else | 404 page | public |

### 1.2 Accounts

| Method | Path | Purpose | Access |
| --- | --- | --- | --- |
| GET, POST | `/register` | Show and submit registration | guest |
| GET, POST | `/login` | Show and submit login | guest |
| POST | `/logout` | End the session | member and above, CSRF |
| GET, POST | `/forgot-password` | Request a reset link | guest |
| GET, POST | `/reset-password/{token}` | Set a new password | guest |
| GET | `/verify-email/{token}` | Confirm email address | public |
| POST | `/account/resend-verification` | Send another verification email | member, CSRF, rate limited |
| GET | `/account` | Bookings and profile tabs | member |
| POST | `/account/profile` | Change name and phone | member, CSRF |
| POST | `/account/password` | Change password | member, CSRF |
| POST | `/account/newsletter` | Toggle newsletter opt-in | member, CSRF |
| POST | `/account/delete-request` | Ask for account deletion | member, CSRF |
| GET | `/account/bookings/{ref}` | Booking detail | member, owner only |
| POST | `/account/bookings/{ref}/cancel` | Cancel a booking | member, owner only, CSRF |

### 1.3 Booking, payment and tickets

| Method | Path | Purpose | Access |
| --- | --- | --- | --- |
| GET | `/book/{slug}` | Booking page (seats, promo, phone) | member |
| POST | `/book/{slug}/promo` | Check a promo code, returns JSON | member, CSRF |
| POST | `/book/{slug}` | Create the booking and the seat hold, then redirect to `/pay/{ref}` | member, CSRF |
| GET | `/pay/{ref}` | Payment page in its current state | member, owner only |
| POST | `/pay/{ref}/start` | Start an STK Push; takes an optional new phone number | member, owner only, CSRF, rate limited |
| GET | `/pay/{ref}/status` | Booking and payment status, returns JSON, polled every 3 seconds | member, owner only |
| GET | `/tickets/{ref}` | Ticket page | member, owner only, booking confirmed |
| GET | `/tickets/{ref}/{n}/qr.png` | QR image for ticket number n | member, owner only |
| GET | `/tickets/{ref}/{n}/card.png` | Downloadable ticket image | member, owner only |
| POST | `/tickets/{ref}/email` | Email the tickets again | member, owner only, CSRF, rate limited |
| POST | `/hooks/{secret}/stk` | Safaricom payment result callback | the secret path only, no CSRF, 64 KB limit |

### 1.4 Door staff

| Method | Path | Purpose | Access |
| --- | --- | --- | --- |
| GET | `/staff/scan` | Scanner page | staff, admin |
| POST | `/staff/checkin` | Check in a scanned code for an event, returns JSON | staff (assigned events), admin; CSRF |
| GET | `/staff/search` | Find tickets by name, phone or reference, returns JSON | staff (assigned events), admin |
| POST | `/staff/checkin/manual` | Mark a found ticket as checked in | staff (assigned events), admin; CSRF |
| GET | `/staff/events/{id}/count` | Checked in and expected, returns JSON | staff (assigned events), admin |

### 1.5 Admin

All admin routes need the admin role, CSRF on every POST, and write an audit log entry for every change.

| Area | Routes (all under `/admin`) |
| --- | --- |
| Dashboard | `GET /admin` |
| Events | `GET /events`, `GET /events/new`, `POST /events`, `GET /events/{id}/edit`, `POST /events/{id}`, `POST /events/{id}/publish`, `POST /events/{id}/unpublish`, `POST /events/{id}/cancel`, `POST /events/{id}/duplicate`, `GET /events/{id}/bookings`, `GET /events/{id}/guests.csv`, `POST /events/{id}/staff` (assign door staff) |
| Bookings | `GET /bookings`, `GET /bookings/{id}`, `POST /bookings/{id}/cancel`, `POST /bookings/{id}/refund`, `POST /bookings/{id}/confirm` (manual confirm from a receipt), `GET /bookings.csv` |
| Payments | `GET /payments`, `GET /payments/{id}`, `POST /payments/{id}/resolve` (clear a flag with a note) |
| Payment reports | `GET /payment-reports`, `GET /payment-reports/{id}`, `POST /payment-reports/{id}/resolve` |
| Gallery | `GET /albums`, `POST /albums`, `GET /albums/{id}`, `POST /albums/{id}`, `POST /albums/{id}/photos` (upload), `POST /photos/{id}` (edit alt text, focal point, hide), `POST /albums/{id}/reorder`, `POST /photos/{id}/delete`, `POST /albums/{id}/delete` |
| Lodges | `GET /lodges`, `POST /lodges`, `GET /lodges/{id}/edit`, `POST /lodges/{id}`, `POST /lodges/{id}/delete` |
| Promo codes | `GET /promos`, `POST /promos`, `POST /promos/{id}`, `POST /promos/{id}/deactivate` |
| FAQ | `GET /faqs`, `POST /faqs`, `POST /faqs/{id}`, `POST /faqs/{id}/delete`, `POST /faqs/reorder` |
| Settings | `GET /settings`, `POST /settings` |
| Users | `GET /users`, `GET /users/{id}`, `POST /users/{id}/role`, `POST /users/{id}/deactivate`, `POST /users/{id}/activate` |
| Newsletter | `GET /newsletter.csv` |
| Audit | `GET /audit` |

### 1.5.1 Navigation map

The header links to Home, Events, Trips and Lodges, Gallery and Support. The account menu leads to My bookings and Profile. Event cards lead to event pages, event pages to booking, booking to payment, payment to tickets. Admin and staff pages are not linked from any public page; admins and staff are given their addresses, and the account menu shows an Admin or Scanner link only to people with that role.

## 2. Visitor and account flows

In every flow the server decides; the browser only shows the result. Each table lists the steps in order and what happens when a step fails.

### 2.1 Visitor decides to book

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | A visitor arrives from a link (WhatsApp, Instagram, search) on `/events/{slug}` or `/` | Unknown slug: 404 page with a button to Events |
| 2 | They read the page: price, date, meeting point, seats left | Event is past or cancelled: banner, no booking card |
| 3 | They press Book now | Logged out: go to step 4. Logged in: go to `/book/{slug}` |
| 4 | The server sends them to `/login?next=/book/{slug}` | `next` must be a path on this site; anything else is ignored and they land on `/account` |
| 5 | They log in, or choose "Create an account" which keeps `next` | See 2.2 and 2.3 |
| 6 | After login they arrive on `/book/{slug}` | If the event sold out meanwhile: the booking page shows "Sold out" with a link back |

### 2.2 Registration

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | The visitor opens `/register` (a logged-in member is redirected to `/account`) | None |
| 2 | They submit name, email, phone, password, terms checkbox and the optional news checkbox | Honeypot field filled: respond with the normal success page but create nothing |
| 3 | The server checks the rate limit (10 per IP per hour) | Over the limit: 429 page "Too many attempts, try again later" |
| 4 | It validates every field and normalises email (lowercase) and phone (`2547XXXXXXXX`) | Field errors shown, typed values kept except the password |
| 5 | It checks the password against the common-password list | "That password is too easy to guess" |
| 6 | In one transaction it hashes the password, inserts the user, records the terms acceptance time and the newsletter choice, and queues a verification email | Unique violation on email or phone: the matching field error, nothing created |
| 7 | It creates a session and sets the cookie | None |
| 8 | It redirects to `next` or `/account` with a flash message "Welcome, Brian. Check your email to confirm your address" | None |

### 2.3 Login

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | The visitor submits email and password to `/login` | None |
| 2 | The server checks the lockout counters (5 failures per account or 20 per IP in 15 minutes) | Locked: "Too many tries. Please wait 15 minutes" |
| 3 | It looks up the user by lowercase email. If none exists it still runs a password hash against a dummy value so the response time is the same | Not found or wrong password: "Email or password is incorrect"; the failure is counted |
| 4 | It checks `is_active` | Deactivated: "This account has been turned off. Contact support" |
| 5 | It creates a new session, sets the cookie, and redirects to `next` (validated) or `/account`. An admin is sent to `/admin` | None |
| 6 | If the stored password hash uses older parameters it is re-hashed with current ones now | None |

### 2.4 Forgot and reset password

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | The visitor submits their email to `/forgot-password` | Rate limit: the same neutral message, nothing sent |
| 2 | The page always answers "If that email is registered, we have sent a link. It works for 60 minutes" | None |
| 3 | If the user exists, a 32-byte token is created, its hash stored with `expires_at` now plus 60 minutes, and an email queued | None |
| 4 | They open `/reset-password/{token}` | Unknown, expired or used token: "This link has expired" with a button to ask for a new one |
| 5 | They submit a new password twice | Mismatch or weak password: field errors |
| 6 | In one transaction: update the hash, set the token's `used_at`, revoke every session of that user | None |
| 7 | Redirect to login with "Password changed. Log in with your new password" | None |

### 2.5 Email verification

| Step | What happens |
| --- | --- |
| 1 | A token valid for 7 days is emailed at registration and when the member presses "Resend" on a banner shown to unverified members |
| 2 | Opening `/verify-email/{token}` sets `email_verified_at` and shows "Email confirmed" |
| 3 | Expired or used: the page explains and offers a new link to logged-in members |
| 4 | If the client decides verification is required before booking (PRD Q4), `/book/{slug}` shows a "Confirm your email first" page with the resend button for unverified members |

### 2.6 Profile, password change, deletion, logout

| Flow | What happens | If it goes wrong |
| --- | --- | --- |
| Edit name or phone | Validate as in registration; a phone that already belongs to another account is refused | Field error |
| Change email | Not in v1; shown as "Contact support to change your email" | None |
| Change password | Needs the current password; on success other sessions are revoked and the current one is rotated | Wrong current password: field error |
| Request deletion | A confirm dialog explains that records the law requires are kept without personal details; the request is written to the audit log and emailed to the admin, who completes it within 30 days; the member is logged out and told | None |
| Newsletter toggle | Updates the stored opt-in with a timestamp; every email carries an unsubscribe link that works without logging in | None |
| Logout | `POST /logout` revokes the session row, clears the cookie, redirects to Home | None |

## 3. Booking and M-Pesa payment flow

The diagram shows the main path; the tables below list every step and every failure. The rule behind all of it: a booking is confirmed only when Safaricom reports the payment, and the browser never decides that.

&#91;embedded content: booking and payment flow · 2 decisions, 1 confirmed path\]

The seat check happens inside the database, not in the page. After the phone prompt, only a successful result from Safaricom leads to a confirmed booking; any other result sends the member back to try again while the hold lasts.

### 3.1 Step by step

| # | Who | What happens | Failure and what the member sees |
| --- | --- | --- | --- |
| 1 | Member | Opens `/book/{slug}`. The server checks the event is published, in the future, not cancelled, and has seats | Sold out or past: the page says so and links back |
| 2 | Member | Chooses 1 to 5 seats, optionally enters a promo code, confirms 18+ if required, checks the phone number | Over the seat limit: field error. Promo invalid: message, total unchanged |
| 3 | Browser | Promo check calls `POST /book/{slug}/promo` and shows the new total (display only) | None |
| 4 | Member | Presses "Pay KES X with M-Pesa", sent as `POST /book/{slug}` | CSRF or session problem: back to login with `next` kept |
| 5 | Server | Re-checks everything from the database and recalculates the total itself, ignoring any amount from the browser | Mismatch with the displayed total: the page reloads with the correct total and a notice |
| 6 | Server | Starts one transaction: if the member already has a pending booking for this event it reuses it; otherwise runs `UPDATE events SET seats_held = seats_held + n WHERE id = $1 AND status = 'published' AND seats_held + n <= capacity` | Zero rows updated: rollback, "Only N seats are left" or "Sold out", nothing created |
| 7 | Server | In the same transaction inserts the booking (`pending_payment`, `expires_at` = now plus the hold minutes, price and discount snapshot, reference) and commits | Database error: 500 page, no hold remains because the transaction rolled back |
| 8 | Server | Redirects to `/pay/{ref}` | None |
| 9 | Browser | Loads `/pay/{ref}`, which shows the waiting state and immediately calls `POST /pay/{ref}/start` | Booking already confirmed: go to the tickets page. Expired: expired state |
| 10 | Server | Checks ownership, status `pending_payment`, hold not expired, no live payment already exists (the unique index enforces this), rate limit (5 per booking) | Live payment exists: reuse it and show the waiting state |
| 11 | Server | Inserts a `payments` row (`initiated`), gets an access token, calls Daraja STK Push with amount, phone, callback URL, booking reference | Daraja refuses or times out after 5 s: payment `failed`, the member sees "We couldn't start the payment. Nothing was charged. Try again" |
| 12 | Server | Stores `checkout_request_id` and `merchant_request_id`, sets the payment `pending` | None |
| 13 | Member's phone | Safaricom shows the PIN prompt. The member enters the PIN, cancels, or ignores it | See the result table below |
| 14 | Browser | Polls `GET /pay/{ref}/status` every 3 seconds and renders the matching state | Network error: shows "keep this page open" and keeps trying |
| 15 | Safaricom | Posts the result to `/hooks/{secret}/stk` | Never arrives: the worker queries Daraja after 2 minutes |
| 16 | Server | Runs the callback procedure in the Technical Requirements, section 5.5, in one transaction | Unknown ID or amount mismatch: logged, payment flagged, admin alerted |
| 17 | Server | On success sets the payment `succeeded`, the booking `confirmed`, creates one ticket per seat, queues the confirmation email, writes the audit entry | None |
| 18 | Browser | The next poll receives `confirmed` and redirects to `/tickets/{ref}` | None |

### 3.2 What each result does

| Result | Payment status | Booking status | Member sees | Next |
| --- | --- | --- | --- | --- |
| Paid, amount matches | `succeeded` | `confirmed` | Payment received | Tickets |
| Paid, amount differs | `flagged` | stays `pending_payment` | "We received a payment we need to check. We will email you" | Admin resolves |
| Cancelled on the phone | `cancelled` | stays `pending_payment` until the hold ends | "You cancelled the payment. Nothing was charged" | Try again |
| Wrong PIN, low balance, unreachable | `failed` | stays `pending_payment` | The matching message | Try again |
| No answer after 2 minutes | `pending`, then decided by the status query | unchanged | "We haven't heard back yet" | Worker decides |
| No final answer after 10 minutes | `timeout` | unchanged | "We could not confirm this payment" | Hold ends; member may report it |
| Paid after the hold ended, seats still free | `succeeded` | `confirmed` | Payment received | Tickets |
| Paid after the hold ended, seats gone | `succeeded` | `needs_refund` | "We received your payment after the hold ended. We will refund you" | Admin refunds |
| Duplicate callback | unchanged | unchanged | nothing new | Ignored |

### 3.3 Hold expiry

A worker runs every 30 seconds. For each `pending_payment` booking past `expires_at` it sets the booking to `expired` and subtracts its seats from `seats_held` in one transaction, using `FOR UPDATE SKIP LOCKED` so two runs never process the same booking. A payment still `pending` for an expired booking is left alone: if the money arrives later, the late-payment rules apply.

## 4. Tickets, check-in, cancellation, refunds and payment issues

### 4.1 Getting and showing a ticket

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | After confirmation the server has created one ticket per seat, each with a random code | If ticket creation fails the whole confirmation transaction rolls back and the payment stays `succeeded` with the booking `pending_payment`; the reconciliation job retries and alerts the admin |
| 2 | The confirmation email links to `/tickets/{ref}` | Email delayed: the member can open My bookings and find the tickets there |
| 3 | The member opens the page, which checks ownership and that the booking is `confirmed` | Not their booking: 404. Not confirmed: redirected to the pay page |
| 4 | QR images are rendered from the ticket codes on request | None |
| 5 | The member downloads an image or prints; "Email these tickets to me" queues another email (limit 5 per hour) | Rate limit message |

### 4.2 Check-in at the door

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | Staff open `/staff/scan` and choose the event (staff see only events assigned to them) | No events: message to ask an admin |
| 2 | The browser asks for camera permission and starts reading | Denied: instructions plus the manual search |
| 3 | A QR is read. If it does not start with `KSA1:` the scanner says "Not a KSA ticket" without calling the server | None |
| 4 | The page posts the code and event ID to `POST /staff/checkin` | No connection: grey "No connection. Not checked in" and nothing is saved |
| 5 | The server runs the single `UPDATE tickets ... WHERE code = $1 AND event matches AND booking confirmed AND checked_in_at IS NULL RETURNING` statement (Technical Requirements 6.4) | None |
| 6 | One row returned: valid. The server returns name, seat and reference, writes `checked_in_at` and `checked_in_by`, and the counter updates | None |
| 7 | No row: a second lookup explains why. Used before: amber with the time and scanner. Different event: red with the right event. Booking cancelled or refunded: red "Ticket cancelled". Unknown code: red "Not a valid ticket" | None |
| 8 | Manual path: staff search by name, phone or reference, pick a ticket, press Mark as checked in; the same update runs | Already used: shown as in step 7 |
| 9 | The audit log records every manual check-in with the staff member | None |

An admin can undo a mistaken check-in from the guest list; the undo is logged.

### 4.3 Member cancels a booking

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | From My bookings the member presses Cancel on a confirmed booking whose event has not started | Event started: button absent; direct request returns an error page |
| 2 | The server works out the refund tier from the time left (PRD 5.2) and shows a confirm dialog with the tier, the exact amount and what happens to the tickets | None |
| 3 | On confirm, one transaction: booking `cancelled`, `cancelled_at` and refund amount stored, `seats_held` reduced by the seats, tickets voided, audit entry written | Event started in the meantime: rollback and message |
| 4 | If the refund amount is above zero, a `refunds` row is created with status `due`, the admin is alerted by email and sees it on the dashboard | None |
| 5 | The member gets an email saying what was cancelled and what to expect | None |

### 4.4 Admin refunds and cancels

Refunds in v1 are paid by hand from the club's M-Pesa account.

| Step | What happens | If it goes wrong |
| --- | --- | --- |
| 1 | The admin opens the Refunds list (bookings with a due refund or the status `needs_refund`) | Empty: nothing to do |
| 2 | They send the money from the M-Pesa app or portal to the paying number | None |
| 3 | In the booking they press Mark refunded and enter the amount, the method and the M-Pesa transaction code | The amount may not exceed what was paid; the code must not be blank |
| 4 | One transaction: refund row `paid`, booking `refunded`, tickets voided if not yet, audit entry | None |
| 5 | The member receives an email with the amount and code | None |
| 6 | When the club cancels an event the admin presses Cancel event: the event becomes `cancelled`, booking is blocked, every confirmed booking is given a due refund of its full amount, and every member is emailed | Many emails: the outbox sends them in batches |

### 4.5 A member says they paid but got no ticket

| Step | What happens |
| --- | --- |
| 1 | On the pay page or Support the member opens Report a payment issue and enters the receipt number, phone, amount and optional reference |
| 2 | The server stores a `payment_issues` row and searches `payments` by receipt number, then by phone and amount near the time |
| 3 | If a successful payment with that receipt exists and its booking is confirmed, the member is told "Your booking is confirmed. Your tickets are in My bookings" and the report is closed automatically |
| 4 | If the payment exists but the booking is not confirmed, the report is marked `needs_review` and shown to the admin with the match and a Manually confirm button |
| 5 | If nothing matches, the report is marked `unmatched` and the admin checks the club's M-Pesa statement |
| 6 | When the admin resolves it, the member is emailed the outcome. Manually confirming a booking records who did it, why, and the receipt used, and the receipt number can only be attached once |

### 4.6 Event changes

| Change | Effect |
| --- | --- |
| Admin edits the title, text or photos | Visible at once; nobody is emailed |
| Admin changes date, time or place of an event with bookings | A warning asks for confirmation; every booked member is emailed with the new details and the refund option (PRD BR-13) |
| Admin lowers capacity | Refused if the new capacity is below `seats_held` |
| Admin raises capacity | Allowed at once |
| Admin changes the price | Applies to new bookings only |
| Admin unpublishes an event with bookings | Refused; cancel it instead |
| Event time passes | The event moves to Past automatically, any `pending_payment` booking is expired by the worker |

## 5. State machines, notifications and endpoint contracts

### 5.1 Booking states

The diagram below shows every allowed move. The database rejects any other move because every status change goes through one function that checks the current status first.

&#91;embedded content: booking states · 6 states, 9 moves\]

A booking is only paid for on the top row. The bottom row holds the late-payment cases that need an admin.

| From | To | Trigger | Effect on `seats_held` |
| --- | --- | --- | --- |
| (new) | `pending_payment` | Member presses Pay and seats are available | Plus the seats |
| `pending_payment` | `confirmed` | Successful payment verified | None (already held) |
| `pending_payment` | `expired` | Hold ends | Minus the seats |
| `pending_payment` | `cancelled` | Member abandons from My bookings | Minus the seats |
| `expired` | `confirmed` | Late payment and seats still free | Plus the seats again, with the atomic check |
| `expired` | `needs_refund` | Late payment and seats gone | None |
| `confirmed` | `cancelled` | Member or admin cancels, or the club cancels the event | Minus the seats; tickets voided |
| `cancelled` | `refunded` | Admin records the refund | None |
| `needs_refund` | `refunded` | Admin records the refund | None |

An admin who presses Mark refunded on a confirmed booking moves it through `cancelled` to `refunded` in one transaction.

### 5.2 Payment states

| Status | Meaning | Moves to |
| --- | --- | --- |
| `initiated` | Row created, Daraja not yet answered | `pending`, `failed` |
| `pending` | Daraja accepted the request; waiting for the member | `succeeded`, `failed`, `cancelled`, `timeout`, `flagged` |
| `succeeded` | Safaricom reported success and the amount matched | final |
| `failed` | Wrong PIN, low balance, unreachable, request refused | final |
| `cancelled` | The member cancelled on the phone | final |
| `timeout` | No final answer within 10 minutes | `succeeded` if a callback arrives later; otherwise final |
| `flagged` | Success reported but something is wrong (amount differs, unknown receipt, duplicate receipt) | `succeeded` or `failed` after an admin decision |

A booking can have several payments over time (retries) but only one live payment (`initiated` or `pending`) at once.

### 5.3 Event, ticket, refund and report states

| Object | States and moves |
| --- | --- |
| Event | `draft` to `published`; `published` to `cancelled`; `published` to `completed` automatically after it starts. A `draft` can be deleted if it has no bookings |
| Ticket | `valid` to `used` (scan); `valid` to `voided` (booking cancelled or refunded); `used` back to `valid` only by an admin undo |
| Refund | `due` to `paid`; `due` to `waived` when the admin decides no refund is owed (with a reason) |
| Payment report | `open` to `auto_closed` (matched a confirmed booking), `needs_review` (matched a payment with no confirmed booking), `unmatched` (no match); each of the last two to `resolved` |
| Notification | `queued` to `sent`, or `queued` to `failed` to `queued` again with backoff, finally `gave_up` |
| Session | active until `expires_at` or `revoked_at` |

### 5.4 Who is told what

| Event | Member | Admin | Channel |
| --- | --- | --- | --- |
| Registered | Welcome and verification link | none | Email |
| Password reset requested | Reset link | none | Email |
| Booking confirmed | Reference, event, seats, link to tickets | none | Email (SMS optional) |
| Payment failed or hold expired | Reason and retry link if possible | none | Email |
| Late payment accepted | Booking confirmed | none | Email |
| Late payment, seats gone | "We are refunding you" | Alert: refund due | Email |
| Payment flagged | "We are checking your payment" | Alert with details | Email |
| Member cancels | Cancellation and refund tier | Alert if a refund is due | Email |
| Refund recorded | Amount and M-Pesa code | none | Email |
| Event cancelled | Cancellation and refund steps | Summary of refunds due | Email |
| Event date or place changed | New details and refund option | Count of members told | Email |
| Payment report submitted | Report number | Report with the match | Email |
| Payment report resolved | Outcome | none | Email |
| 24 hours before an event (phase 2) | Time, meeting point, ticket link | none | Email (SMS optional) |
| Backup failed, callback errors, disk above 80 percent | none | Alert to the developer | Email or chat |

### 5.5 JSON endpoint contracts

All JSON responses use `Content-Type: application/json`, UTF-8, and never include another member's data.

**`GET /pay/{ref}/status`**

```json
{
  "booking_status": "pending_payment",
  "payment_status": "pending",
  "expires_at": "2026-11-28T12:34:56Z",
  "seconds_left": 482,
  "message_code": "waiting_for_pin",
  "redirect": null
}
```

`message_code` is one of `waiting_for_pin`, `paid`, `cancelled_on_phone`, `wrong_pin`, `low_balance`, `unreachable`, `taking_long`, `hold_expired`, `flagged`, `failed`. When the booking is confirmed `redirect` is `/tickets/{ref}`. The wording for each code lives in the templates, not in the JSON.

**`POST /book/{slug}/promo`** with `{"code":"WELCOME10","seats":3}`

```json
{ "valid": true, "discount_kes": 700, "total_kes": 6300, "message_code": "applied" }
```

or `{ "valid": false, "message_code": "not_valid_for_event" }`. This call only previews. The real discount is recalculated when the booking is created.

**`POST /staff/checkin`** with `{"code":"KSA1:...","event_id":"..."}`

```json
{ "result": "valid", "holder": "Brian Otieno", "seat": "2 of 3", "reference": "KSA-7K3M9P", "checked_in": 38, "expected": 50 }
```

`result` is `valid`, `already_used` (with `used_at` and `used_by`), `wrong_event` (with the correct event title), `cancelled`, or `unknown`.

**`GET /staff/search?event_id=...&q=...`** returns up to 20 tickets with `ticket_id`, `holder`, `phone_last3`, `reference`, `seat` and `checked_in_at`.

Errors use the same envelope everywhere: `{ "error": { "code": "rate_limited", "message": "Too many tries", "request_id": "7F3K2" } }` with the matching HTTP status (400, 401, 403, 404, 409, 422, 429, 500).

---

## 7. Instalment, Credit & Policy Flows (Implemented)

### 7.1 Lipa Mdogo Mdogo (Instalments) Flow
```
User chooses 'Pay in instalments' on /events/{slug}/book
  │
  ├─ Validates age (20+) and accepts T&Cs
  ├─ Calculates min deposit: 50% of total price
  └─ POST /book/{slug}/hold -> Booking created with plan='instalment', status='pending_payment'
       │
       ▼
  Payment Screen (/book/{ref}/pay)
  Member enters phone, initiates STK push for deposit (or higher)
       │
       ▼
  M-Pesa STK Callback / Reconciliation Query
       │
       ├─ If amount >= deposit:
       │    Booking.status -> 'reserved'
       │    Booking.paid_kes += amount
       │    Seats stay held (events.seats_held)
       │    NO tickets/QR issued
       │    Poll endpoint returns redirect: '/account' (shows Reserved badge & remaining balance)
       │
       └─ Member pays subsequent instalments via /account/bookings/{ref}/pay
            │
            ├─ Enforces min instalment (KES 500 or full remaining balance)
            │
            └─ When paid_kes == total_kes:
                 Booking.status -> 'confirmed'
                 Official QR tickets generated in the same transaction
                 Poll endpoint returns redirect: '/tickets/{ref}'
```

### 7.2 Forfeiture to Credit Flow
```
Background Job runs every 5 minutes (Advisory Lock protected)
  │
  ▼
Queries reserved bookings WHERE balance_due_at + grace_hours < now()
  AND no live (initiated/pending) payment exists (FOR UPDATE SKIP LOCKED)
  │
  ▼
For each expired reserved booking:
  1. Booking.status -> 'forfeited'
  2. Release seats held (events.seats_held -= seats)
  3. Release promo usage if applied
  4. Create carry-forward credit for paid_kes (expires in 90 days)
  5. Insert audit_log event
  6. Dispatch SMS/email notification to member informing them of forfeiture and credit
```

### 7.3 Cancellation Flow (Section 5 Policy Engine)
```
Member clicks 'Cancel Booking' on /account
  │
  ▼
POST /account/bookings/{ref}/cancel
  │
  ├─ Verify booking belongs to member and is in ('confirmed', 'reserved', 'pending_payment')
  ├─ Lock booking FOR UPDATE
  │
  ├─ Notice Window Check:
  │    ├─ Notice >= 48 Hours:
  │    │    Eligible for Carry-Forward Credit per Section 5
  │    │    Create credit in `credits` table for paid_kes (valid 90 days)
  │    │    Booking.refund_tier = 'tier_transfer_carryforward'
  │    │
  │    └─ Notice < 48 Hours:
  │         Late cancellation: non-transferable and forfeited per Section 5
  │         No credit created, no cash refund
  │         Booking.refund_tier = 'tier_late_forfeited'
  │
  ├─ Update Booking.status -> 'cancelled'
  ├─ Release seats held (events.seats_held -= seats)
  ├─ Void tickets in `tickets` table (voided_at = now())
  ├─ Record audit_log row
  └─ Send cancellation notification with credit amount (if applicable)
```

---

## 9. Email Verification & Role Management

### Email Verification
- **Registration**: On `POST /register`, the user is logged in immediately and an `email_verify` token (32 random bytes, stored as SHA-256 hash, 48-hour expiry) is created so the `verify_email` email is queued via the notifications outbox (email only). Booking and payments remain usable for unverified accounts.
- **Confirming Email**: `GET /verify-email?token=...` renders a confirmation page without consuming the token (protecting against mail-scanner link prefetching). `POST /verify-email` consumes the token once and sets `users.email_verified_at`.
- **Resend & Password Reset**: Logged-in unverified users see a prompt on `/account` and can trigger `POST /verify-email/resend` (rate-limited to 3/hour per user and 10/hour per IP, invalidating older unused `email_verify` tokens). Completing a password reset via `POST /reset-password` also sets `email_verified_at` if it was `NULL`.

### Members Tab & Role Management
- **Admin Members (`/admin/members`)**: Admin-only directory with summary metrics, status/role filters (`all`, `new7`, `unverified`, `staff`, `admin`, `inactive`), LIKE-escaped search, 50/page pagination, and per-row verification resend.
- **Role Changes (`POST /admin/members/{id}/role`)**:
  - Promoting to `admin` requires an active, non-anonymised account with a verified email, and enforces a cap of 5 active admins.
  - Removing `admin` cannot target the acting admin or remove the last remaining active admin.
  - Every admin promotion/demotion requires the acting admin's password and typed target email confirmation, runs in a single transaction, revokes all target sessions, writes an `audit_log` entry, and queues email notifications to the target and all other active admins.
  - Door-staff assignment (`member` <-> `staff`) continues via `/admin/staff`.
