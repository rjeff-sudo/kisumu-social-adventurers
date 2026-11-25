# Kisumu Social Adventures: Product Requirements Document

Nov 23, 2026 · @jeff

## 1. Overview

Kisumu Social Adventures (KSA) is a members' website where people in Kisumu find upcoming outings, trips and nights out, create an account, pay for a seat with M-Pesa, and receive a QR ticket. This document defines what the v1 website must do. It does not say how it is built; that is in the Technical Requirements (document 2).

| Item | Detail |
| --- | --- |
| Product name | Kisumu Social Adventures (previously drafted as Kisumu Social Club) |
| Client | Kisumu Adventurers, the club that runs the outings |
| Developer | Jeff Ronnie Odhiambo, Zone01 Kisumu |
| Proposed domain | kisumusocialadventurers.co.ke (client to confirm and register) |
| Document status | Draft v0.1, written before client sign-off |
| Reference prototype | The Gemini-generated, Claude-refined HTML prototype (home, events, trips and lodges, gallery, support) |

### 1.1 The problem

The client asked for four things: accounts and login, upcoming and previous events with photos, event booking with M-Pesa, and later extras (galleries per event, a support page, trips, camping, clubbing nights and lodges, an admin dashboard). The website has to let a stranger understand what the club does within seconds, trust it enough to register, and pay without messaging anyone.

### 1.2 Goals

| ID | Goal | How we will know |
| --- | --- | --- |
| G1 | A visitor can see every upcoming event with date, place, price and seats left, without logging in | Public pages load without an account |
| G2 | A member can book and pay for seats in under 2 minutes from the event page | Timed manual test on a mid-range Android phone on 4G |
| G3 | A paid booking always produces a ticket, and an unpaid one never does | Reconciliation shows zero confirmed bookings without a successful payment |
| G4 | An event can never be sold past its capacity | Concurrency test with simultaneous bookings for the last seat |
| G5 | Club staff can create events, see bookings and check people in at the door without developer help | Admin completes these tasks in a handover session |
| G6 | Past events and their photos build the club's reputation | Gallery pages grouped per event, with a lightbox |

### 1.3 Non-goals for v1

Online card payments, a mobile app, multi-city expansion, a public blog, chat between members and marketplace features are not part of v1. The full list is in section 3.

### 1.4 Glossary

| Term | Meaning |
| --- | --- |
| Event | Anything with a date, place, price and capacity that a member can book: a social outing, a clubbing night, a day trip |
| Trip | An event flagged as a trip: multi-day or out of town, such as the Maasai Mara safari |
| Lodge or campsite | A listing for a place to stay or camp; shown on the Trips and Lodges page |
| Seat | One place at an event; a booking buys 1 to 5 seats |
| Booking | A member's request for seats at one event, with a status |
| Hold | Seats reserved for a short time (10 minutes proposed) while the member pays |
| Ticket | A QR code issued after payment, one per seat |
| STK Push | The M-Pesa prompt that appears on the member's phone asking for their PIN |
| Till or Paybill | The M-Pesa business number that receives the money; must belong to the client |
| Check-in | Staff scanning a ticket at the door to mark it used |
| Member | A registered user with an account |

## 2. Users and roles

The site has four kinds of user. Each can do only what the table below allows, and the server enforces this, not just the buttons on screen.

| Role | Who they are | Has an account |
| --- | --- | --- |
| Visitor | Anyone browsing, not logged in | No |
| Member | A registered person who books events | Yes, role `member` |
| Door staff | A club helper who scans tickets at an event | Yes, role `staff` |
| Admin | Club organiser who manages events, bookings and content | Yes, role `admin` |

The earlier schema sketch had only `member` and `admin`. This document adds `staff`, so that a door volunteer can check people in without being able to see payments or edit events. The schema document includes it.

### 2.1 Personas

**Visitor (Achieng, 24).** Saw a photo of a lake cruise on Instagram. Wants to know the date, price and how to pay before she creates an account. Success: she finds the event in two taps and understands it without reading a paragraph.

**Member (Brian, 28).** Books for himself and three friends. Wants one payment for four seats, a ticket he can show on his phone, and a way to see his past bookings. Success: he pays with M-Pesa and gets four QR codes, or one booking with four seat codes.

**Door staff (Mercy).** Stands at a campsite entrance with a phone and weak signal. Needs to scan a QR code, see green for valid or red for invalid or already used, and move on. Success: a scan result in under 2 seconds on a normal connection.

**Admin (the club organiser).** Is not technical. Needs to add an event with photos, change a price, see who has paid, and export the guest list. Success: creates a full event in under 5 minutes.

### 2.2 Permissions matrix

| Capability | Visitor | Member | Door staff | Admin |
| --- | --- | --- | --- | --- |
| View home, events, trips and lodges, gallery, support | Yes | Yes | Yes | Yes |
| Register and log in | Yes | n/a | n/a | n/a |
| Book seats and pay | No | Yes | No | Yes (test bookings) |
| View own bookings and tickets | No | Yes | No | Yes |
| Cancel own booking before the cut-off | No | Yes | No | Yes |
| Report a payment issue | No | Yes | No | Yes |
| Scan and check in tickets | No | No | Yes, assigned events only | Yes |
| Create and edit events, trips, lodges | No | No | No | Yes |
| Upload gallery photos and manage albums | No | No | No | Yes |
| View all bookings, payments, guest lists | No | No | Guest list for assigned events only | Yes |
| Refund or manually confirm a booking | No | No | No | Yes |
| Manage users and roles | No | No | No | Yes |
| View audit log | No | No | No | Yes |

An admin must never be able to promote themselves silently: every role change is written to the audit log.

## 3. Scope

Version 1 is the smallest site that lets a member find an event, pay and get a ticket, plus the admin tools to run it. Everything else is phased so the client has something live early.

| Area | Phase 1 (launch) | Phase 2 (after launch) | Out of scope |
| --- | --- | --- | --- |
| Public pages | Home, Events, Event detail, Trips and Lodges, Gallery, Support, About, Terms, Privacy | Blog or news, testimonials fed from real reviews | Multi-language versions |
| Accounts | Register, log in, log out, forgot and reset password, profile, change password | Email verification enforced, social login | Login with Facebook or Google in v1 |
| Booking | Book 1 to 5 seats, seat hold, STK Push payment, confirmation, QR tickets, my bookings, admin-made promo codes | Group discounts, waitlist, instalment payments (see 3.3) | Card or PayPal payments |
| Tickets | QR per seat, ticket page, PDF or image download, email copy | Wallet pass, transfer ticket to a friend | Resale marketplace |
| Check-in | Staff scan page, valid or used feedback | Offline scanning | Hardware scanners |
| Refunds | Admin marks a booking cancelled or refunded and records it; money is refunded by hand through M-Pesa | Automated reversal through the Daraja reversal API | Automatic refunds in v1 |
| Gallery | Albums per event, photo lightbox, admin upload | Member photo submissions with moderation | Video hosting |
| Support | Payment issue form, contact details, FAQ | Ticket thread with replies in the site | Live chat |
| Admin | Events, bookings, payments, guest list export, gallery, support inbox, users | Reports and charts, bulk messaging | Accounting software integration |
| Notifications | Booking confirmation and payment failure by email; SMS if the client pays for a provider | WhatsApp messages | Push notifications |

### 3.1 Out of scope for the whole project

- Running the club's till or accounting. The site records payments; it does not replace bookkeeping.
- Writing the club's marketing copy or taking its photos.
- Securing the client's M-Pesa business account. The client owns it and must supply the credentials.
- Legal advice. The Terms and Privacy pages are drafted from templates and the client should have them reviewed.

### 3.2 Constraints

- The client's budget was around KES 10,000 in the chat; Jeff proposed KES 13,000. Whether hosting and the domain are included in that price is not settled. See section 7.
- Going live with M-Pesa needs the client's own paybill or till and Safaricom approval. Until then the site runs on the Daraja sandbox.
- The prototype is front-end only. All payment, QR and admin behaviour in it is simulated and has to be built for real.
- Images and the hero video must be rights-cleared. The Magical Kenya video used in the prototype is not the client's and has to be replaced before launch.

### 3.3 What the prototype shows that needs a decision

The prototype was generated by a design tool and refined with you. Several things in it were never agreed with the client or are not backed by any feature. Each one needs a ruling before the page copy is final.

| Prototype item | Problem | v1 decision |
| --- | --- | --- |
| "Lipa Mdogo Mdogo" flexible pay: deposit now, weekly M-Pesa instalments, "0% interest", balance due 24 hours before departure (hero card, hero text, FAQ, footer) | Not built. It needs payment schedules, reminders, partial refunds and a rule for unpaid balances. "0% interest" is a claim the club must be able to stand behind | Not in v1. Remove the wording everywhere until the client rules on Q15; phase 2 if wanted |
| "45+ Trips Host" and "99.4% M-Pesa Success" | Invented by the design tool | Remove. Show only figures the client confirms; "200+ members" came from the client |
| Newsletter box ("Never miss a secret getaway or flash discount") | Collects emails with no consent wording | Keep. Add an opt-in line, store the address in a `newsletter_subscribers` table, and include an unsubscribe link in every message. The site sends no campaigns in v1; the club exports the list |
| Promo code field (demo code KSC10, 10% off) | Fake code | Real admin-created promo codes (BKG-11) |
| WhatsApp button and footer number +254 712 345 678 | Placeholder number | Use the club's real WhatsApp number (Q11). The floating button stays because members expect that channel |
| Footer address "Dunga Boardwalk / CBD, Kisumu" | Placeholder | Show a real address or only "Meeting points are on each event page" |
| "Admin" in the top menu and "Client Admin Portal" in the footer | Shown to every visitor | Remove from public pages. Admins use `/admin` directly and door staff use `/staff/scan` |
| Gallery text "download high-resolution photos" | Not promised in this document, and the photos show people | No download button in v1; reconsider after photo consent is settled |
| FAQ refund wording (100% refund 7 or more days before, 50% voucher within 48 hours) | Written by the design tool, not the client; leaves 2 to 7 days undefined | Replaced by the final policy from Q3 (see 5.2) |
| Footer links "Privacy Policy" and "Terms of Service" both open Support | No such pages exist | Separate `/privacy` and `/terms` pages |
| Booking opens in a pop-up window | A pop-up is lost on refresh or the back button while a payment is pending | Booking and payment get their own pages (`/book/{slug}`, `/pay/{ref}`) |
| 18+ notice bar about ID at check-in | Matches BR-20 | Keep as a dismissible notice on the Events and event pages for clubbing events |

## 4. Functional requirements

Every requirement has an ID so it can be traced into the schema, the flows and the test plan. Priority: M = must have for launch, S = should have for launch, C = could wait for phase 2.

### 4.1 Accounts and authentication (AUTH)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| AUTH-1 | A visitor can register with full name, email, phone and password | Account is created only if all four fields are valid; the user is logged in afterwards or sent to the login page (client to choose) | M |
| AUTH-2 | Email must be unique, case-insensitive | Registering `Jeff@x.com` after `jeff@x.com` fails with "This email is already registered" | M |
| AUTH-3 | Phone must be a valid Kenyan mobile number and unique | `0712345678`, `+254712345678` and `254712345678` are all stored as `254712345678`; a second account with any of those is refused | M |
| AUTH-4 | Password must be at least 8 characters and not in a short list of common passwords | `password`, `12345678` are refused with a plain message; a 8+ character non-common password is accepted | M |
| AUTH-5 | Passwords are stored only as a salted slow hash | No plain text or reversible form exists in the database or logs | M |
| AUTH-6 | A member can log in with email and password | Correct details start a session; wrong email or wrong password shows the same message "Email or password is incorrect" | M |
| AUTH-7 | Login attempts are rate limited | After 5 failed attempts for one account or 20 from one IP in 15 minutes, further attempts are refused for 15 minutes with a clear message | M |
| AUTH-8 | A member can log out | The session is revoked on the server, not just the cookie cleared | M |
| AUTH-9 | Forgot password by email | A one-time link valid for 60 minutes lets the user set a new password; the same link works once; all other sessions of that user are revoked after reset | M |
| AUTH-10 | Email verification | A verification link is sent on registration. In v1 an unverified user can browse but cannot book (client to confirm) | S |
| AUTH-11 | A member can edit name and phone, and change password | Changing password asks for the current one and revokes other sessions; changing phone re-validates format and uniqueness | M |
| AUTH-12 | A member can request deletion of their account | The request is logged; the admin processes it within 30 days; booking and payment records are kept for the legal retention period but anonymised | S |
| AUTH-13 | Sessions expire | Idle for 30 days or absolute 90 days logs the user out; the admin session is shorter (12 hours) | M |

### 4.2 Events (EVT)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| EVT-1 | The Events page lists upcoming events, soonest first, and a separate section of past events, latest first | An event moves from upcoming to past automatically once its start time has passed | M |
| EVT-2 | Each listing shows cover photo, title, type, date and time, place, price in KES, and seats left or "Sold out" | Seats left = capacity minus seats booked or held; it never shows a negative number | M |
| EVT-3 | Visitors can filter by category (social, adventure, safari, clubbing), by month, and search by title or place | Filters work without a page reload and the URL reflects them so they can be shared | S |
| EVT-4 | An event detail page shows full description, photo gallery, itinerary, what is included, meeting point, what to bring, price, seats left, and a Book button | The Book button asks a visitor to log in first and returns them to the same event afterwards | M |
| EVT-5 | A past event page shows its photos and no Book button | Past events never accept bookings, even by direct request to the server | M |
| EVT-6 | A sold-out event shows "Sold out" and no Book button | Booking the last seat at the same moment as another user results in exactly one success | M |
| EVT-7 | A cancelled event is clearly marked and cannot be booked | Existing bookings are flagged for refund in the admin area | M |
| EVT-8 | Each event has a unique readable URL | `/events/lake-victoria-sunset-cruise` style slug, never changes after publication unless the admin edits it deliberately | M |
| EVT-9 | Event pages have proper titles, descriptions and share images for WhatsApp, Facebook and X link previews | Pasting an event link into WhatsApp shows its title, photo and short text | S |

### 4.3 Trips, lodges and campsites (TRP)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| TRP-1 | The Trips and Lodges page has two parts: trips (bookable events flagged as trips) and lodges and campsites (informational listings) | Trips use the same booking flow as any event | M |
| TRP-2 | A lodge or campsite listing shows name, location, photos, description, amenities, rough price per night and an enquiry contact | Admin edits these without a developer | M |
| TRP-3 | Lodges are not bookable in v1 | The call to action is "Enquire" and opens the support form or a WhatsApp link prefilled with the lodge name | M |
| TRP-4 | Admin can feature a lodge on the home page | A featured flag controls what appears in the home section | C |

### 4.4 Booking (BKG)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| BKG-1 | A logged-in member chooses 1 to 5 seats for one event | Choosing 0 or 6 seats is refused; choosing more than the seats left is refused with the number left | M |
| BKG-2 | The booking summary shows event, date, seats, price per seat, discount (if any), total and the phone number to be charged | Total = seats x price per seat minus discount, in whole shillings | M |
| BKG-3 | The member can change the M-Pesa phone number to pay with | The paying number can differ from the account phone; it is validated the same way | M |
| BKG-4 | Creating a booking holds the seats for 10 minutes | Held seats count against capacity; a countdown is shown; the hold length is a setting the admin can change | M |
| BKG-5 | An unpaid booking expires automatically when the hold ends | Seats return to the pool within 1 minute of expiry; the booking shows as expired | M |
| BKG-6 | A member cannot hold the same event twice at once | A second booking attempt for the same event while one is pending sends them back to the pending one | S |
| BKG-7 | A member sees all their bookings with status | Statuses shown: pending payment, confirmed, cancelled, expired, refunded | M |
| BKG-8 | A member can cancel a confirmed booking until the event starts; the refund depends on the tier in section 5.2 | The tier and refund amount are shown before the member confirms; after the event starts the Cancel button is gone | M |
| BKG-9 | Each booking has a short unique reference | Format `KSA-` plus 6 letters or digits, no confusing characters (no 0, O, 1, I); replaces the old #KSC prefix in the prototype | M |
| BKG-10 | Prices are fixed at the time of booking | Later price edits do not change existing bookings | M |
| BKG-11 | A member can enter a promo code on the booking page | A valid code lowers the total and the booking stores the discount. An unknown, expired, used-up or wrong-event code shows a plain message. Codes are created by the admin | S |

### 4.5 Payment with M-Pesa (PAY)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| PAY-1 | Pay with an M-Pesa STK Push to the chosen number | The member sees "Check your phone and enter your M-Pesa PIN" and the page waits for the result | M |
| PAY-2 | The page learns the result without the user refreshing | The page checks status every 3 seconds for up to 2 minutes, then offers "Try again" or "I paid, check again" | M |
| PAY-3 | A booking is confirmed only when the server has proof of payment from Safaricom | The browser reporting success never confirms a booking; only the callback or a status query does | M |
| PAY-4 | The amount received must equal the booking total | A mismatch flags the payment for the admin and does not issue tickets automatically | M |
| PAY-5 | Failure reasons are shown in plain language | Cancelled by user, wrong PIN, insufficient funds, request timed out each have a message and a Retry button | M |
| PAY-6 | A member can retry payment while the hold is active | A new attempt never creates a second live payment for the same booking | M |
| PAY-7 | Duplicate callbacks from Safaricom are harmless | Receiving the same callback twice produces one confirmation and one set of tickets | M |
| PAY-8 | Missing callbacks are recovered | If no callback arrives in 2 minutes, the server asks Safaricom for the status itself | M |
| PAY-9 | Money received after a hold expired is handled | If seats are still free the booking is confirmed; otherwise the payment is flagged for refund and the member is told | M |
| PAY-10 | The M-Pesa receipt number is stored and shown on the ticket page | Searchable by admin | M |
| PAY-11 | Admin can manually confirm a booking from an M-Pesa receipt | Used when a payment succeeded but the system missed it; the action records who did it and why | S |

### 4.6 Tickets and check-in (TKT, CHK)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| TKT-1 | One ticket per seat is created when a booking is confirmed | Booking 3 seats creates 3 tickets, each with its own code | M |
| TKT-2 | Ticket code is random and unguessable | At least 128 bits of randomness; not derived from the booking reference | M |
| TKT-3 | The ticket page shows event, date, place, holder name, reference, seat number and a QR code | Readable on a phone in bright sunlight; has an "Add to home screen" friendly layout | M |
| TKT-4 | A ticket can be downloaded as an image or PDF and is also emailed | The email contains a link to the ticket page; the attachment is optional | S |
| TKT-5 | A ticket is valid only for a confirmed, non-cancelled booking | A refunded or cancelled booking invalidates its tickets immediately | M |
| CHK-1 | Door staff and admins can scan a QR code from the browser camera | Result is one of: valid (green), already used with time (amber), invalid (red), wrong event (red) | M |
| CHK-2 | A valid scan marks the ticket used exactly once | Two staff scanning the same ticket at once produce one success and one "already used" | M |
| CHK-3 | Staff can search by name, phone or reference if the QR will not scan | Result shows the same fields and can mark attendance manually | S |
| CHK-4 | Staff see a live count of checked in versus expected | Updates on every scan | S |

### 4.7 Gallery (GAL)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| GAL-1 | The gallery page groups photos in albums, one album per event | Each album shows title, event date and photo count | M |
| GAL-2 | Clicking a photo opens a lightbox with next, previous, close and keyboard support | Escape closes it; arrow keys move between photos | M |
| GAL-3 | Photos load fast | Thumbnails are small; the large version loads only when opened; images lazy-load | M |
| GAL-4 | Admin creates albums and uploads multiple photos at once | Accepts JPG, PNG, WebP up to 10 MB each; the server resizes and strips location data | M |
| GAL-5 | Admin can reorder, set a cover photo, hide or delete photos | Deleting a photo removes the files from storage | M |
| GAL-6 | A photo with an identifiable person can be removed on request | Support form has a "Remove my photo" reason; admin process documented | M |

### 4.8 Support (SUP)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| SUP-1 | The Support page has a hero, FAQ, contact details and the Report a Payment Issue form | The general "Send us a Message" card has been removed from the prototype; the payment issue form is centred | M |
| SUP-2 | Report a Payment Issue asks for booking reference (optional), M-Pesa receipt number, phone used, amount, and a note | The server tries to match the receipt to a payment and shows the admin the match | M |
| SUP-3 | A member who is logged in has name, phone and email prefilled | Logged-out visitors can still submit with an email or phone | M |
| SUP-4 | The submitter sees a confirmation with a ticket number | Duplicate submissions within 1 minute are blocked | S |
| SUP-5 | Forms are protected from spam | A hidden honeypot field and rate limit; a CAPTCHA only if abuse appears | M |

### 4.9 Admin dashboard (ADM)

| ID | Requirement | Acceptance criteria | Pri |
| --- | --- | --- | --- |
| ADM-1 | Admin login uses the same account system with a role check | Non-admins get 403 for every admin URL and API route | M |
| ADM-2 | Dashboard home shows upcoming events with seats sold, money collected, and items needing attention (flagged payments, open support items) | Numbers match the database | M |
| ADM-3 | Create, edit, publish, unpublish, cancel and duplicate events | Duplicating copies everything except date and bookings | M |
| ADM-4 | Bookings list with filters by event, status, date, search by name, phone, reference, receipt | Export to CSV | M |
| ADM-5 | Per-event guest list export | CSV with name, phone, seats, reference, checked-in status | M |
| ADM-6 | Payments list with status and raw M-Pesa result | Flagged payments are highlighted | M |
| ADM-7 | Mark a booking refunded and record the refund method and reference | Releases the seats and voids the tickets | M |
| ADM-8 | Manage gallery albums, lodges and trips content | See GAL and TRP | M |
| ADM-9 | Manage users: view, deactivate, change role | Every change is written to the audit log with who, what, when | M |
| ADM-10 | Audit log is viewable and cannot be edited from the interface | Entries are append only | S |
| ADM-11 | Settings page for hold minutes, max seats per booking, support email, and contact numbers | Changes apply without redeploying | S |

### 4.10 Notifications (NTF)

| ID | Trigger | Channel | Content | Pri |
| --- | --- | --- | --- | --- |
| NTF-1 | Registration | Email | Welcome and verification link | M |
| NTF-2 | Password reset requested | Email | Reset link, expires in 60 minutes | M |
| NTF-3 | Booking confirmed | Email, SMS optional | Reference, event, seats, link to tickets | M |
| NTF-4 | Payment failed or hold expired | Email | Plain reason and link to retry if still possible | S |
| NTF-5 | Booking cancelled or refunded | Email | What happened and refund note | M |
| NTF-6 | Event reminder, 24 hours before | Email, SMS optional | Time, meeting point, ticket link | C |
| NTF-7 | Event cancelled or changed | Email | New details or refund process | M |
| NTF-8 | Payment issue form submitted | Email to admin and a copy to the submitter | Ticket number and details | M |

## 5. Business rules

These are the rules the system enforces. Values marked proposed are my defaults; the client must confirm or change them before launch (they are collected again in section 7.3).

| ID | Rule | Value |
| --- | --- | --- |
| BR-1 | Currency | Kenyan shillings (KES), whole numbers only, no cents |
| BR-2 | Seats per booking | 1 to 5 (admin can change in settings) |
| BR-3 | Capacity | Set per event by the admin; sold plus held seats can never exceed it |
| BR-4 | Seat hold while paying | 10 minutes (proposed) |
| BR-5 | Payment method | M-Pesa STK Push only in v1 |
| BR-6 | Who can pay | Any Safaricom number; it need not match the account phone |
| BR-7 | Ticket | One QR ticket per seat; the booker's name is on all tickets unless the admin allows names per seat later |
| BR-8 | Booking closes | When the event starts, or earlier if the admin sets a cut-off (for example 2 hours before) |
| BR-9 | Member cancellation (tiers) | Tiered, see 5.2 (proposed) |
| BR-10 | Refund on member cancellation, early tier | Tiered, see 5.2 (proposed; client to confirm) |
| BR-11 | Refund, late tier | Tiered, see 5.2; the admin may override and the override is logged |
| BR-12 | Club cancels the event | Full refund to every paying member; the admin works through a refund list |
| BR-13 | Event rescheduled | Existing bookings stay valid; members are emailed; members who cannot attend may cancel for a full refund within 7 days (proposed) |
| BR-14 | Refund method | Done manually by the club from its M-Pesa account in v1; the admin records the date and reference |
| BR-15 | Price changes | Never affect existing bookings |
| BR-16 | Free events | Price of 0 is allowed; booking skips payment and confirms immediately |
| BR-17 | Discounts | The booking has a discount field. Admin-created promo codes (a percentage or a fixed amount, with a start, an end and a maximum number of uses) can be entered on the booking page, and the booking stores the discount it received |
| BR-18 | Ticket reuse | A ticket works once. After it is scanned it shows as used |
| BR-19 | Reference format | `KSA-` plus 6 characters from an alphabet without 0, O, 1, I |
| BR-20 | Minimum age | Events marked 18+ (clubbing) require the member to confirm they are 18 or older at booking. ID checks are the club's responsibility at the door |
| BR-21 | Account per person | One account per email and one per phone number |
| BR-22 | Data retention | Bookings and payment records are kept 7 years for tax and dispute reasons (client to confirm); sessions and expired tokens are deleted after 30 days |
| BR-23 | Time zone | All times are shown in East Africa Time (UTC+3) and stored in UTC |

### 5.1 Booking status rules

| Status | Meaning | Can move to |
| --- | --- | --- |
| pending\_payment | Seats held, waiting for payment | confirmed, expired, cancelled |
| confirmed | Paid, tickets issued | cancelled, refunded |
| expired | Hold ended without payment | confirmed or needs\_refund, when a late payment arrives (PAY-9) |
| cancelled | Cancelled by the member or admin before refund | refunded |
| refunded | Money returned and recorded | none |
| needs\_refund | Money arrived after the hold expired and the seats were gone (PAY-9) | refunded |

The full state machines, including payment and event states, are drawn in the Application Flow (document 4).

### 5.2 Refund tiers (proposed, client to confirm)

The first and third rows come from the wording currently in the prototype FAQ. The middle row is my proposal to close the gap the prototype leaves.

| When the member cancels | What they get | Where it comes from |
| --- | --- | --- |
| 7 or more days before the event | 100% refunded to M-Pesa, or a free credit for another event | Prototype FAQ |
| From 48 hours up to 7 days before | 50% refunded or credited | My proposal |
| Less than 48 hours before | A 50% voucher, no cash refund | Prototype FAQ |
| After the event starts, or no-show | Nothing | My proposal |
| The club cancels or reschedules and the member cannot attend | 100% refunded (BR-12, BR-13) | My proposal |

In v1 a "credit" or "voucher" means the admin issues a one-off promo code for that value. There is no stored balance on the account. The tier and the exact amount are shown to the member before they confirm the cancellation, and the amount is stored on the booking.

## 6. Non-functional requirements

| ID | Area | Requirement | How it is checked |
| --- | --- | --- | --- |
| NFR-1 | Page speed | Home page first content visible in under 3 seconds on 4G, total page weight under 2.5 MB excluding the hero video, which loads after the page | Lighthouse mobile run and a throttled DevTools test |
| NFR-2 | Hero video | Under 4 MB, no audio, a poster image shown first, and the video is skipped on Data Saver or slow connections | Manual test with throttling |
| NFR-3 | Mobile first | Fully usable at 360 px width; no sideways scrolling; tap targets at least 44 px | Real phone test and DevTools |
| NFR-4 | Browsers | Latest two versions of Chrome, Safari, Firefox, Edge and Samsung Internet | Manual smoke test |
| NFR-5 | Availability | Target 99.5% monthly (about 3.6 hours of downtime); planned work at night, announced | Uptime monitor |
| NFR-6 | Capacity | Handle 200 concurrent visitors and 30 simultaneous booking attempts on the smallest VPS | Load test before launch |
| NFR-7 | Security | Passwords hashed, cookies HttpOnly and Secure, CSRF protection, input validation, rate limits, HTTPS only, admin routes role-checked | Security checklist in the Implementation Plan |
| NFR-8 | Payment integrity | No booking is confirmed without verified payment; money handling is idempotent | Automated tests with duplicate and out-of-order callbacks |
| NFR-9 | Backups | Database backed up daily and kept 14 days, off the server; a restore test before launch and monthly after | Restore drill log |
| NFR-10 | Privacy | Compliant with the Kenya Data Protection Act, 2019: collect only needed data, state the purpose, allow access and deletion, secure it | Privacy page and a data inventory |
| NFR-11 | Accessibility | Aim for WCAG 2.1 AA: contrast, keyboard use, labels, alt text, focus states, reduced motion | Axe or Lighthouse plus keyboard test |
| NFR-12 | Logging | Every payment event, login, role change and admin action is logged with time, actor and result; no passwords, PINs or full tokens in logs | Log review |
| NFR-13 | Observability | Errors alert the developer by email or chat within 5 minutes | Triggered test alert |
| NFR-14 | Maintainability | One command to run locally, one to run tests, one to deploy; migrations are versioned | Documented in the repository README |
| NFR-15 | Browser support for the scanner | The ticket scanner works on Chrome for Android and Safari on iPhone with camera permission | Device test |
| NFR-16 | Time accuracy | Server clock synchronised; hold expiry decided on the server, never the browser | Code review |
| NFR-17 | SEO | Server-rendered pages, titles, descriptions, sitemap and robots file, structured event data | Search Console check after launch |
| NFR-18 | Content safety | Uploaded images are re-encoded, size limited, and never executed | Upload tests |

On NFR-6: these are my planning numbers, not measured ones. The load test in the Implementation Plan replaces them with real figures.

## 7. Success, assumptions, risks and open questions

### 7.1 Success measures

These are measured from the database after launch. No target is promised to the client; the first month sets the baseline.

| Measure | Source |
| --- | --- |
| Registered members | users table |
| Bookings per event and seats sold against capacity | bookings and events |
| Payment success rate (succeeded / initiated) | payments |
| Share of bookings paid within the hold | bookings |
| Support items about payments per 100 bookings | support messages |
| Page speed score on mobile | Lighthouse monthly |

### 7.2 Assumptions

- The club runs events often enough to justify an online booking system (roughly weekly or fortnightly).
- Members mostly use Android phones on mobile data and pay with M-Pesa.
- The club can obtain a till or paybill in its own name; if not, the money flow must be redesigned.
- The club supplies event text and photos, and has permission to publish the people in them.
- The prototype's "200+ members" figure came from the client; every other statistic on the site is placeholder and gets removed or confirmed.
- Support is handled by one or two club admins, not a full team.

### 7.3 Open questions for the client

| # | Question | Why it matters | Proposed default |
| --- | --- | --- | --- |
| Q1 | Whose M-Pesa till or paybill will receive the money, and can it be used for the API? | Needed to go live; sets who is responsible for reconciliation | Client registers a Lipa na M-Pesa till or paybill and gives the developer sandbox access first |
| Q2 | How long should unpaid seats be held? | Too short and people lose seats; too long and seats are blocked | 10 minutes |
| Q3 | What is the refund policy? | Drives cancellation and refund rules (BR-9 to BR-14) | Section 5 defaults |
| Q4 | Should accounts require email verification before booking? | Affects sign-up friction | Verify, but allow browsing |
| Q5 | Is there a maximum age or an 18+ rule for clubbing nights? | BR-20 | 18+ confirmation checkbox |
| Q6 | Who will be door staff, and do they have smartphones with data? | Check-in design | Phone scanner with a manual search fallback |
| Q7 | Do they want SMS tickets? Safaricom bulk SMS or a provider has a cost | Notification budget | Email only for launch |
| Q8 | Who writes event content and uploads photos? | Admin training | One or two named admins |
| Q9 | Which domain and who pays for the domain, hosting and yearly renewals? | Pricing | Client pays and owns the domain; developer manages hosting |
| Q10 | Do they have the right to use the hero video and every photo? | Copyright and consent | Replace the Magical Kenya clip with the club's own footage |
| Q11 | Is there a real physical office or contact number to show on the Support page? | Content | Use only real details |
| Q12 | Do trips and lodges need online booking later? | Phase 2 scope | Enquiry only in v1 |
| Q13 | Is the Kakamega Rainforest Canopy Hike a real event, and do they have a photo? | It is the only event without a photo | Hide until a photo exists |
| Q14 | Should the page colours follow the new deep green logo, or the blue and sunset orange agreed earlier? | The prototype is teal | Decide before the UI document is final |
| Q15 | Does the club really want Lipa Mdogo Mdogo (deposit plus weekly instalments)? If yes: what deposit, what schedule, what happens to unpaid balances, and are deposits refundable? | It is a large feature and the prototype already advertises it | Phase 2; remove the wording until then |
| Q16 | Which promo codes does the club want at launch, and who creates them? | BKG-11 and the discount rules | Admin creates them in the dashboard |

### 7.4 Risks

| Risk | Likelihood | Impact | Mitigation |
| --- | --- | --- | --- |
| Safaricom production approval takes longer than planned | Medium | High: no live payments | Apply early; launch with sandbox for demo and a manual till process as fallback |
| Client has no business till of their own | Medium | High | Resolve Q1 in week one |
| Double-booking or lost payments | Low if built as specified | High | Atomic seat update, idempotent callbacks, reconciliation job, tests |
| Fake or forged callbacks | Low | High | Secret callback path, verify with a status query before issuing tickets |
| Scope grows after the price is agreed | High | Medium | Phase 1 and phase 2 split; change requests priced separately |
| One-person development bottleneck | Medium | Medium | Documentation, simple stack, deploy scripts |
| Copyright claim over video or photos | Medium | Medium | Replace third-party media; keep written permission for people in photos |
| Server outage or data loss | Low | High | Daily off-server backups, monitoring, restore drill |
| Low adoption because members keep booking by message | Medium | Medium | Link the site from every post; make booking faster than a chat |

### 7.5 Release plan

| Release | Contents | Gate to move on |
| --- | --- | --- |
| Demo | The current prototype, front end only, used for client approval | Client signs off the design and answers Q1 to Q14 |
| Beta | Real accounts, events, booking and sandbox M-Pesa on a staging server | Full booking test passes with the sandbox |
| Launch | Production server, live till, real events, admin trained | Launch checklist in the Implementation Plan is complete |
| Phase 2 | Items marked phase 2 in section 3, chosen by what members actually ask for | Agreed with the client after one month of data |

---

## 8. Production Overhaul: Lipa Mdogo Mdogo, Carry-Forward Credits & Policy Engine (Implemented)

### 8.1 Lipa Mdogo Mdogo (Instalment Payments)
- **Concept & Purpose**: Allows members to pay for adventures in small instalments until the total booking amount is fully paid.
- **Deposit Requirement**: First instalment must be at least 50% (`instalment_deposit_percent = 50`) of the total price (after promo discount, rounded up).
- **Subsequent Instalments**: Each subsequent payment must be at least KES 500 (`instalment_min_kes = 500`) OR the whole remaining balance, whichever is smaller. Payments are strictly capped at the remaining balance.
- **Seat Retention & Ticket Issuance**:
  - Paying the deposit reserves the seat immediately, incrementing `events.seats_held`.
  - The booking status transitions to `reserved`.
  - **No tickets or QR codes are issued** while in `reserved` status. Gate check-in is strictly refused.
  - Upon paying the final balance (`paid_kes = total_kes`), the booking status transitions to `confirmed` in the same database transaction, and official QR tickets are issued.
- **Deadline & Automatic Forfeiture**:
  - Balance is due by default 72 hours before the event departure (`balance_due_hours_before_event = 72`), or per an admin-defined `events.balance_due_at` override.
  - A background worker running every 5 minutes evaluates expired deadlines (`balance_due_at + grace_hours`).
  - If a reserved booking passes its deadline and has no live payment, it is automatically transitioned to `forfeited`.
  - Forfeited bookings release their held seats back to the public pool and release promo code usage.
  - All funds paid towards the forfeited booking are converted into an active Carry-Forward Credit with 90-day validity.

### 8.2 Carry-Forward Credits Ledger
- **Architecture**: Implemented as an immutable, auditable credits ledger (`credits` and `credit_uses` tables), eliminating manual cash refund liabilities.
- **Cancellation Policy (T&C Section 5)**:
  - Cancellations made **>= 48 hours** prior to event start: All funds paid (`paid_kes`) are issued as a carry-forward credit valid for 90 days (`credit_validity_days = 90`).
  - Cancellations made **< 48 hours** prior to event start or no-shows: Strictly non-refundable and non-transferable per Section 5; booking is cancelled with forfeiture and no credit is issued.
- **Checkout Credit Application**:
  - Active, unexpired credits are deducted at checkout, applied oldest-expiry-first.
  - Deductions are recorded in `credit_uses`.
  - Any remaining price difference is paid via M-Pesa.
- **Credit Expiry Worker**: Nightly job transitions expired credits (`expires_at < now()`) to status `'expired'` and sends a 14-day reminder warning before expiration.

### 8.3 Event Departure Countdown Timer
- **Live Departure Countdown**: Displays days, hours, minutes, and seconds remaining until departure in East Africa Time (`Africa/Nairobi`).
- **Configuration**: Managed globally via `countdown_enabled` setting and per-event via `events.show_countdown` admin control.
- **UX States**:
  - Future events (> 0 seconds): Shows real-time dynamic countdown.
  - In-progress events: Dynamically transitions to a green "Happening now" badge.
  - Cancelled or postponed events: Countdown badge is suppressed.
- **Resilience**: Server-rendered fallback with client-side JavaScript interval timer.

### 8.4 Legal Terms & 20+ Age Gate
- **11-Section Terms & Conditions**: Updated in `terms.html` to reflect complete club policies (Booking & Payment, Medical Fitness, Conduct & Safety, Age Policy, Cancellations & Carry-Forward Credits, Media Consent, Liability, etc.).
- **Age Policy (20+)**: Members must explicitly confirm they are 20 years of age or older upon registration and checkout.
- **Version Tracking**: `terms_versions` table stores published versions (`v1.0`). `terms_version` and `terms_accepted_at` are tracked across user accounts and booking records.
- **Draft Status**: Instalment payment terms are clearly marked `DRAFT PENDING CLIENT APPROVAL`.

### 8.5 Production Security & Financial Hardening
- **Production Seed Guard**: Dev seed (`cmd/seed`) strictly refuses to run when `APP_ENV=production`. Removed from `render.yaml`.
- **Admin CLI**: Privileged administrative accounts are provisioned via `ksa admin create --email` with argon2id hashing and non-echoing terminal inputs.
- **Concurrency & Concurrency Invariant**:
  - Atomic seat updates via `UPDATE events SET seats_held = seats_held + n WHERE id = $1 AND seats_held + n <= capacity`.
  - Single-transaction payment processing (`ProcessPaymentResult`) with `FOR UPDATE` row locking.
  - Partial unique index `payments_one_live_per_booking` prevents duplicate concurrent STK pushes.
  - Strict database invariant `paid_kes = SUM(succeeded payments)` enforced in transactions and verified by scheduled invariant audits.
  - Constant-time secret path validation (`subtle.ConstantTimeCompare`) and raw M-Pesa payload storage.
