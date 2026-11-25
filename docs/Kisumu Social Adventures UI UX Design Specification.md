# Kisumu Social Adventures: UI/UX Design Specification

Nov 23, 2026 · @jeff

## 1. Design foundations

The site should feel like the club's best Saturday: warm, outdoorsy, a bit playful, and easy to use with one thumb on a phone in bright sun. This section sets the rules every page follows. The prototype was the starting point; where it differs, this document wins.

### 1.1 Principles

1. **Show the experience first.** Real club photos and video lead every page. No stock photos of strangers, no placeholder statistics.
2. **Book in as few taps as possible.** Price, date, seats left and the Book button are visible without scrolling on an event card and on the event page.
3. **Mobile first.** Design at 360 px wide first, then widen. Most visitors will arrive from a WhatsApp or Instagram link on an Android phone.
4. **Say what happens next.** Every payment, error and empty screen tells the person what to do, in plain words.
5. **Readable in sunlight.** Text contrast of at least 4.5 to 1, body text at least 16 px, tap targets at least 44 px.
6. **Light on data.** Compressed images, one small CSS file, a skippable hero video. Many members pay per megabyte.

### 1.2 Brand and logo

- Use `logo-adventures.png` (transparent background; the checkerboard version was cut out earlier). Ask the client for an SVG or a high-resolution original for print and sharper rendering.
- Header height 64 px on desktop and 48 px on mobile; footer 80 px. Never stretch, rotate, recolour or place it on a busy photo without a solid backing.
- Keep clear space around it equal to a quarter of its height.
- The logo already contains the name and the tagline "Escape, Explore, Connect", so the text wordmark beside it in the prototype header is hidden on mobile and kept only on wide screens where it fits.
- The name is written "Kisumu Social Adventures" in running text. The domain spelling is "kisumusocialadventurers.co.ke" with an "er", as it was given for the domain; keep each spelling as it is until the client says otherwise.

### 1.3 Colour

The logo uses a deep forest green ring, a sunset orange and gold sky, lake blue water and cream lettering. The prototype is teal and does not match it. Option A below follows the logo and is my recommendation. Option B keeps the earlier lake blue and sunset orange direction. The client chooses (PRD question Q14); either is a change of tokens only, not a redesign.

Contrast figures are computed, not estimated.

| Token | Option A (logo) | Option B (blue and orange) | Use | Contrast |
| --- | --- | --- | --- | --- |
| `--primary-700` | `#3E5A2E` | `#1F4E79` | Primary buttons, links, active nav | White text on it: 7.76 (A), 8.66 (B) |
| `--primary-800` | `#2F4A22` | `#173A5C` | Hover and pressed | White: 9.89 (A) |
| `--primary-50` | `#EEF3E8` | `#E3EEF8` | Soft backgrounds, selected rows | Ink text on it passes |
| `--accent-500` | `#E0731D` (the logo orange) | `#E0731D` | Highlights, badges, big shapes only | White text on it fails (3.16); use ink text on it (5.03) |
| `--accent-700` | `#B34A06` | `#B34A06` | Orange text and icons on light backgrounds, secondary buttons with white text | White on it: 5.39; on cream: 4.89 |
| `--accent-100` | `#FDEBD8` | `#FDEBD8` | Soft highlight panels | n/a |
| `--ink` | `#1B2420` | `#1B2420` | Main text, dark sections | On cream 14.46; white on it 15.91 |
| `--muted` | `#5B6660` | `#5B6660` | Secondary text | On white 5.98; on cream 5.43 |
| `--bg` | `#F7F4EA` | `#F7F4EA` | Page background (warm cream, from the logo lettering) | Reference for the figures above |
| `--surface` | `#FFFFFF` | `#FFFFFF` | Cards, forms | n/a |
| `--border` | `#DDD8C6` | `#DDD8C6` | Card and input borders | Decorative only |
| `--lake-700` | `#1F4E79` | same as primary | Info messages, links in text on Option A | White on it: 8.66 |
| `--success` | `#1E7A3C` | same | Paid, valid ticket | White: 5.38 |
| `--warning-text` on `--warning-bg` | `#8A5A00` on `#FFF4D6` | same | Pending, low seats | 5.41 |
| `--danger` | `#B91C1C` | same | Errors, failed, invalid ticket | White: 6.47 |

Rules: never convey status by colour alone (always an icon and a word); orange is not used for small body text; a coloured background behind text must be checked against the table before use.

### 1.4 Typography

Two families, both under the SIL Open Font License, self-hosted as WOFF2: **Outfit** for headings and buttons, **Inter** for body, forms and tables. The prototype also loads Plus Jakarta Sans and Syne and names a font "Antheroma" that is not installed anywhere; drop all three.

| Style | Font and weight | Mobile size / line | Desktop size / line | Use |
| --- | --- | --- | --- | --- |
| Display | Outfit 800 | 36 / 40 | 56 / 60 | Home hero headline only |
| H1 | Outfit 700 | 28 / 34 | 40 / 46 | Page titles |
| H2 | Outfit 700 | 24 / 30 | 30 / 36 | Section titles |
| H3 | Outfit 600 | 20 / 26 | 22 / 28 | Card titles, subsections |
| Body | Inter 400 | 16 / 26 | 16 / 26 | Paragraphs, descriptions |
| Body small | Inter 400 | 14 / 22 | 14 / 22 | Meta lines, helper text |
| Label | Inter 600 | 14 / 20 | 14 / 20 | Form labels, table headers |
| Caption | Inter 500 | 12 / 18 | 12 / 18 | Image credits, legal lines only |
| Button | Outfit 600 | 16 / 24 | 16 / 24 | All buttons |

The prototype sets most copy at 12 px (`text-xs`) and some at 9 to 11 px. That is too small to read on a phone outdoors; nothing below 12 px ships and body copy is 16 px. Uppercase headings are limited to short labels (such as "UPCOMING") with extra letter spacing, not whole headlines.

### 1.5 Space, shape and depth

| Item | Value |
| --- | --- |
| Spacing scale | 4, 8, 12, 16, 24, 32, 48, 64, 96 px |
| Page side gutter | 16 px on mobile, 24 px from 640 px, 32 px from 1024 px |
| Content width | 1280 px maximum, centred; text blocks 70 characters maximum |
| Breakpoints | 360 (base), 640, 768, 1024, 1280 |
| Corner radius | 8 px small items, 12 px inputs and buttons, 16 px cards, 24 px hero panels, full round for badges |
| Borders | 1 px `--border` |
| Shadow | One soft shadow for raised cards and the sticky bottom bar: `0 2px 8px rgba(27,36,32,0.08)`. No glows, no gradients on buttons |
| Motion | 150 to 200 ms ease-out for hover, focus, accordion and toast. No parallax. Respect `prefers-reduced-motion`: no video, no transitions |

### 1.6 Icons

The prototype loads Font Awesome from a script. Replace it with an inline SVG icon set under a permissive licence (Lucide or Heroicons; confirm the licence text in the repository), used at 20 px next to text and 24 px alone, always with an accessible name when the icon stands alone. Brand icons (WhatsApp, Instagram, Facebook, TikTok) come from the brands' own asset pages or Simple Icons, following each brand's usage rules.

### 1.7 Imagery and video

| Item | Rule |
| --- | --- |
| Photos | Real club photos only, with the right to use them. People who are recognisable have agreed, or the photo is removed on request |
| Aspect ratios | Event card 4:3; event page hero 16:9 (mobile 4:3); album thumbnails 1:1; lodge cards 4:3 |
| Cropping | Each photo stores a focal point (x and y percent), replacing the prototype's `imagePos`; the server crops around it |
| Alt text | Every photo has a short description written by the admin: "Members on a boat at sunset on Lake Victoria". Decorative photos use empty alt text |
| Text on photos | Only on a dark overlay of at least 55 percent, so contrast holds |
| Hero video | Under 4 MB, muted, looping, a poster image, off for reduced motion and for Data Saver. The Magical Kenya clip is not the club's and must be replaced before launch |
| Placeholder when a photo is missing | A flat `--primary-50` block with the logo mark, never a stock image |

### 1.8 Voice and tone

Friendly, short and direct, like a member inviting a friend. English with an occasional Swahili greeting ("Karibu") if the client likes it. No hype claims, no invented numbers, no all-caps shouting. Prices always read "KES 3,500". Dates read "Sat 28 Nov 2026, 3:30 PM" in East Africa Time.

## 2. Component library

Each component is built once as a template partial and a few lines of CSS, then reused. Every interactive component has all the states in its table.

### 2.1 Buttons

Minimum height 48 px (44 px for compact table actions), full-width on mobile when it is the main action, label in Outfit 600 at 16 px, one icon at most.

| Variant | Look | Used for |
| --- | --- | --- |
| Primary | `--primary-700` fill, white text | The one main action on a screen: Book now, Pay with M-Pesa, Register |
| Accent | `--accent-500` fill, ink text (not white) | A single promotional action per page, such as "See upcoming events" in the hero |
| Secondary | White fill, 1 px primary border, primary text | Back, Cancel, View tickets |
| Ghost | No fill, primary text, underline on hover | Low priority links that look like buttons |
| Danger | `--danger` fill, white text | Cancel booking, delete photo (always behind a confirm dialog) |

| State | Behaviour |
| --- | --- |
| Default | As above |
| Hover | Primary goes to `--primary-800`; others darken 6 percent |
| Focus | 3 px outline in `--lake-700` with 2 px offset, always visible with the keyboard, never removed |
| Pressed | Same as hover plus 1 px downward shift |
| Disabled | 50 percent opacity, `aria-disabled`, tooltip or helper text saying why (for example "Choose at least 1 seat") |
| Loading | Label replaced by a spinner and the word "Working…", button stays the same width, further clicks ignored |

### 2.2 Form fields

- Label above the field, 14 px semibold. Never use placeholder text as the label.
- Input height 48 px, text 16 px (smaller text makes iPhones zoom the page), 12 px radius, 1 px border, 2 px primary border on focus.
- Helper text under the field in `--muted`; error text in `--danger` with an alert icon, linked to the field with `aria-describedby`.
- Required fields are marked in the label text ("Email (required)"), not only with a star.
- Phone field shows a fixed "+254" prefix and accepts `07…`, `01…`, `7…` and `+2547…`; the server normalises.
- Password field has a Show button (a real button with a text label), the rule shown before typing, and no "confirm password" box on the login page.
- Seat picker: minus button, number, plus button, each 48 px; the number is announced as "Seats: 2"; the plus button disables at the limit with the reason beside it.
- Validation runs on submit and then on each field's blur; the first error receives focus; the error summary at the top lists each problem as a link to its field.

| Situation | Message |
| --- | --- |
| Name empty | Enter your full name |
| Email invalid | Enter an email address like name@example.com |
| Email taken | That email is already registered. Log in instead? |
| Phone invalid | Enter a Kenyan mobile number like 0712 345 678 |
| Phone taken | That phone number already has an account. Log in instead? |
| Password short | Use at least 8 characters |
| Password common | That password is too easy to guess. Try a longer one |
| Login wrong | Email or password is incorrect |
| Too many attempts | Too many tries. Please wait 15 minutes and try again |
| Seats over limit | Only 3 seats are left for this event |
| Promo invalid | That code is not valid for this event |
| Server error | Something went wrong on our side. Nothing was charged. Try again, or quote reference 7F3K2 to support |

### 2.3 Event card

Anatomy, top to bottom: photo (4:3, lazy, alt text) with a status badge in its top-left corner and a category label top-right; title (H3, two lines maximum, then cut with an ellipsis); a meta row with calendar icon and date and time, then pin icon and place; a footer row with the price ("KES 3,500", Outfit 700) on the left and the seats badge on the right. The whole card is one link to the event page; there is no second button inside it, which avoids two tap targets competing.

| Badge | When | Look |
| --- | --- | --- |
| Seats available | More than 5 seats left and more than 20 percent of capacity | Green tint, check icon, "12 seats left" |
| Low seats | 5 seats or fewer, or 20 percent or fewer | Warning tint, clock icon, "Only 3 left" |
| Sold out | 0 seats | Ink fill, white text, "Sold out" |
| Past | Event has started | Grey tint, "Past event" |
| Cancelled | Admin cancelled | Danger tint, "Cancelled" |
| 18+ | Event flagged adults only | Dark red outline, "18+" |

The thresholds (5 seats, 20 percent) are my proposal and can be changed in settings.

### 2.4 Navigation and page frame

| Part | Desktop | Mobile |
| --- | --- | --- |
| Header | Logo left, links Home, Events, Trips and Lodges, Gallery, Support, then Log in and Register, or the member's name with a menu (My bookings, Profile, Log out). 80 px tall, sticky | Logo and a menu button; the menu opens a full-height panel with large links and the auth buttons at the bottom. 64 px tall, sticky |
| Active page | Underline and bold on the current link, `aria-current="page"` | Same |
| Footer | Logo and one line about the club, quick links, contact (real details only), social icons, Terms and Privacy links, copyright | Stacked, same order |
| Floating WhatsApp button | Bottom right, 48 px, tooltip "Chat with us on WhatsApp" | Same, but moves up when the booking bar is showing |
| Sticky booking bar | Not used | On event pages: price and a Book now button fixed at the bottom of the screen |
| Skip link | "Skip to main content" appears on focus | Same |
| Breadcrumbs | Events > Event name | Hidden |

### 2.5 Feedback and overlays

| Component | Rules |
| --- | --- |
| Toast | Bottom centre, 4 seconds, for light confirmations only ("Saved"). Errors that need action are inline, never a toast. Role `status` |
| Alert box | Info, success, warning, danger variants, with icon, one sentence and an optional link. Used at the top of forms and pages |
| Notice bar | The dismissible 18+ ID notice and any maintenance message; dismissal remembered for the session only |
| Confirm dialog | Only for destructive or money actions: cancel booking, delete photo, refund. Title states the action, body states the consequence and amount, the destructive button is labelled with the verb ("Cancel booking"), focus starts on the safe button, Escape closes |
| Lightbox | Full screen dark overlay, photo fitted to the screen, caption with album name and date, previous and next buttons, close button, swipe on touch, arrow keys and Escape on keyboard, focus trapped inside, background scroll locked, previous and next photos preloaded |
| Tooltip | Hover and focus only for icon buttons; no essential information lives in a tooltip |

### 2.6 Data display

| Component | Rules |
| --- | --- |
| Tabs | Used for Upcoming and Past on Events. They are real links (`?show=past`), so the page works without JavaScript and can be shared |
| Accordion | FAQ. One question per button, `aria-expanded`, the first stays closed by default, answers are plain text with links |
| Status badge | Booking: Pending payment (warning, clock), Confirmed (success, check), Cancelled (grey), Expired (grey), Refunded (info), Needs refund (danger). Payment: Pending, Paid, Failed, Cancelled, Timed out, Flagged. Always icon plus word |
| Stepper | Booking steps Seats, Pay, Ticket, with the current step marked and completed steps ticked |
| Countdown | "Seats held for 08:42", computed from the server expiry time sent with the page, turns warning-coloured under 2 minutes, and on zero reloads to the expired state. Does not use the browser's clock for the decision |
| Tables | Admin tables scroll sideways on desktop only when necessary; below 768 px each row becomes a stacked card with label and value pairs |
| QR ticket card | White card, event title, date and place, holder name, seat "1 of 3", QR at least 220 px with a quiet border, reference, receipt number, a status chip. The site has no dark mode in v1, and tickets always use a white card so the QR stays high contrast |
| Empty state | Icon, one sentence, one action. For example "No upcoming events yet. Follow us on Instagram to hear first" |
| Skeleton | Used only for the staff scanner and admin tables; public pages render complete HTML so need none |

## 3. Public pages

Each page lists its sections top to bottom in the order shown. "Mobile" describes how the same sections stack at 360 px. Data in `code` style comes from the database; everything else is fixed copy.

### 3.1 Home `/`

Title tag: "Kisumu Social Adventures | Outings, trips and nights out in Kisumu".

| # | Section | Content and behaviour | Mobile |
| --- | --- | --- | --- |
| 1 | Dismissible notice bar | "18+ events need a valid Kenyan ID or passport at check-in." Shown only when an upcoming 18+ event exists | One line, wraps |
| 2 | Header | See 2.4 | Menu button |
| 3 | Hero | Background video with poster, dark overlay (65 percent), headline "Discover Kisumu and beyond together." (Display style), one supporting sentence, primary button "See upcoming events", accent button "Book the next event" linking to `next_event.slug`. Supporting sentence: "Join 200+ members for lake cruises, rock climbing, camping and safari trips. Book your seat and pay with M-Pesa." | Headline 36 px, buttons stacked and full width |
| 4 | Next event card | Replaces the prototype's "Live Platform Stats" card, in the same bottom-right position the client asked for. Shows: "Next up", `next_event.title`, date, time, `seats_left`, and a Book button. If there is no upcoming event: "New dates coming soon" and the newsletter field | Moves below the hero text, full width |
| 5 | Featured upcoming events | H2 "Coming up", the next three upcoming events as cards, link "See all events" | One column |
| 6 | How booking works | Three numbered steps: 1 Pick your event and seats. 2 Pay with M-Pesa: enter your number and approve the prompt on your phone. 3 Get your QR ticket: show it at the meeting point. A fourth line under the steps: "Seats are held for 10 minutes while you pay" (the value comes from settings) | Stacked |
| 7 | Recent moments | H2 "Recent moments", four photos from the latest albums as square thumbnails, each opening the lightbox, link "See all albums" | Two by two |
| 8 | Newsletter | Heading, one email field, button "Keep me posted", opt-in sentence and a link to the Privacy page. Success message replaces the form | Stacked |
| 9 | Footer | See 2.4 | Stacked |

Remove from the prototype: the "45+ Trips Host" and "99.4% M-Pesa Success" tiles, the "Lipa Mdogo Mdogo" panel and every "0% interest" line (see PRD 3.3).

### 3.2 Events `/events`

Title tag: "Events and social trips in Kisumu | Kisumu Social Adventures".

| # | Section | Content and behaviour |
| --- | --- | --- |
| 1 | Heading | Small label "Events", H1 "Events and social trips" |
| 2 | Tabs | "Upcoming" and "Past events", real links (`/events` and `/events?show=past`) |
| 3 | Filter bar | Search box (title and place), Category select (All, Social and lakeside, Adventure and hiking, Safari and wildlife, Nightlife and clubbing), Month select built from the months that actually have events. Changing any control updates the URL and the list |
| 4 | Result count | "5 events" with a Clear filters link when any filter is on |
| 5 | Grid | Event cards, one column on mobile, two from 768 px, three from 1024 px. Upcoming sorted soonest first, past sorted latest first. Twelve per page, then a "Show more" link |
| 6 | Empty state | "No events match that. Try another month or clear the filters." with a Clear filters button |

Past cards show the date, the title, the photo, and "See photos" if an album exists; no price and no Book button.

### 3.3 Event detail `/events/{slug}`

Title tag: `title`, `date`, "| Kisumu Social Adventures". Open Graph image is the cover photo. Contains `schema.org/Event` data.

| # | Section | Content and behaviour | Mobile |
| --- | --- | --- | --- |
| 1 | Breadcrumb | Events > `title` | Hidden |
| 2 | Hero image | Cover photo 16:9 with the status and category badges | 4:3 |
| 3 | Title block | H1 `title`; badges (category, 18+, sold out); key facts as icon rows: date and time, meeting point, location, price per seat, seats left | Stacked |
| 4 | Booking card | Sticky on the right at 1024 px and wider: price, seats left, one primary button, a line "Pay with M-Pesa. Tickets arrive instantly", a WhatsApp link for questions | Becomes the sticky bottom bar |
| 5 | About this event | `description`, two or three short paragraphs | Same |
| 6 | What's included | A list with check icons from `included` | Same |
| 7 | What to bring | A list from `to_bring` | Same |
| 8 | Meeting point | `meeting_point` text and a "Open in Google Maps" link if the admin saved coordinates | Same |
| 9 | Cancellation and refunds | A three-row summary of the tiers in PRD 5.2 and a link to the full policy | Same |
| 10 | Photos | If a related album exists: a strip of up to six photos with a link to the album | Two columns |
| 11 | Related events | Up to three other upcoming events | One column |

| State | What the person sees |
| --- | --- |
| Logged out | Book now goes to the login page and returns here afterwards |
| Seats left | Book now goes to `/book/{slug}` |
| Sold out | Button disabled with "Sold out"; text "Want to hear if seats open up? Message us on WhatsApp" (a waitlist is phase 2) |
| Event started or past | Banner "This event has passed" and the photos; no booking card |
| Cancelled | Danger banner with the reason and the refund instructions |
| Draft or unknown slug | 404 page |

### 3.4 Trips and Lodges `/trips-and-lodges`

Title tag: "Trips, lodges and campsites | Kisumu Social Adventures".

| # | Section | Content and behaviour |
| --- | --- | --- |
| 1 | Heading | Label "Multi-day trips and stays", H1 "Trips and lodges", one intro sentence |
| 2 | Upcoming trips | Event cards for events flagged as trips (for example the Maasai Mara safari and the Kit Mikayi camping weekend). They book exactly like any event. Empty state: "No trips announced yet." |
| 3 | Lodges and campsites | Cards in a grid: photo 4:3, name, location with pin icon, "From KES 12,000 per night" from `price_from_kes`, a two-line description, and two actions: "Enquire on WhatsApp" (opens `wa.me` with the text "Hi, I'd like to ask about Rondo Retreat Centre") and "Send an enquiry" (opens Support with the lodge name filled in) |
| 4 | Note | "Lodge prices are guides from the lodges and can change. Confirm before you travel." |

The prototype intro calls the lodges "recommended partner lodges around Kisumu, Maasai Mara, and Naivasha". Only three lodges are listed and none is in Naivasha or the Mara, and a partnership is a claim the club must be able to stand behind. Use "Places we recommend" until the client confirms real partnerships (open question for the client, listed as Q17 in the PRD).

### 3.5 Gallery `/gallery` and `/gallery/{slug}`

Title tag: "Photo albums | Kisumu Social Adventures".

| # | Section | Content and behaviour |
| --- | --- | --- |
| 1 | Heading | Label "Memories", H1 "Photo albums", sentence "Tap a photo to view it full screen." The prototype's promise of "download high-resolution photos" is removed |
| 2 | Album sections | Newest album first. Each: H2 album title, date and photo count, and a grid of square thumbnails (two columns on mobile, three at 768 px, four at 1024 px). Tapping a photo opens the lightbox on that photo, showing the album name and date |
| 3 | Album page | Same grid for one album with all photos, a link to the related event if there is one, and Previous and Next album links |
| 4 | Load more | Albums with more than 24 photos show 24 and a "Show more photos" link |
| 5 | Report a photo | A small "Remove my photo" link in each album footer opens Support with the album filled in (PRD GAL-6) |
| 6 | Empty state | "Photos from our next outing will appear here." |

### 3.6 Support `/support`

Title tag: "Support and FAQ | Kisumu Social Adventures".

| # | Section | Content and behaviour |
| --- | --- | --- |
| 1 | Hero | Kit Mikayi group photo behind a 60 percent dark overlay, label "Help and policies", H1 "Support" in white, as in the prototype |
| 2 | FAQ | Accordion, questions editable by the admin. Starter set: How do I get my ticket after paying? What is the refund and cancellation policy? What if M-Pesa took my money but I got no ticket? How do I change my phone number? Can I bring a friend? What should I bring? The refund answer is filled from the final policy (PRD 5.2), not the prototype wording |
| 3 | Report a payment issue | One centred card, maximum 640 px wide, dark surface to stand out. Fields: M-Pesa receipt number (required, example "QFH872391X"), phone used (required), amount in KES (required), booking reference (optional), a short note (optional, 500 characters), a hidden honeypot field. Logged-in members have their name, phone and email filled. Submit button "Send report". Success state: "Thanks. Your report number is SUP-1042. We will reply by email within one working day." (the promised time is for the club to confirm) |
| 4 | Contact | Real WhatsApp number, real email address, and the office address only if one exists. Placeholders are not shown |
| 5 | Policy links | Terms and Privacy as real pages |

The general "Send us a message" card was removed from the prototype on the client's request, and the remaining payment-issue card is centred.

### 3.7 About, Terms, Privacy, errors

| Page | Content |
| --- | --- |
| About `/about` | The club's story, who runs it, what a typical outing is like, and photos. Written by the client; layout is a narrow reading column with images |
| Terms `/terms` | Booking, payment, refunds, conduct, age limits, photos taken at events, liability. Starts from a template and is reviewed by the client |
| Privacy `/privacy` | What is collected, why, who receives it, retention, member rights, contact for requests (PRD 8.2) |
| 404 | Logo, "We can't find that page", a search box for events and a button to Events. The prototype's wording is kept in spirit |
| 500 | "Something went wrong on our side. Nothing was charged. Please try again." with a request ID that members can quote |
| 403 | "You don't have access to this page" with a login link |
| Maintenance | A static page served by Caddy while the site is down for work: logo, message, WhatsApp contact |

## 4. Account, booking, tickets and admin screens

### 4.1 Register `/register` and Log in `/login`

| Screen | Layout and content |
| --- | --- |
| Register | Centred card 480 px wide on cream. H1 "Create your account". Fields in order: full name, email, phone (+254 prefix), password with rule text "At least 8 characters", a required checkbox "I agree to the Terms and Privacy Policy" (links), an optional checkbox "Send me news about new events". Primary button "Create account". Under it: "Already a member? Log in". The 18+ confirmation is not here; it is asked at booking an 18+ event |
| Log in | Same card. Email, password with Show button, "Forgot password?" link, primary "Log in", "New here? Create an account". After success the member returns to the page they came from |
| Forgot password | One email field. Response always: "If that email is registered, we have sent a link. It works for 60 minutes." |
| Reset password | New password and confirm; success sends the member to login with a green alert |
| Verify email | A page that says "Email confirmed" or explains that the link expired and offers a new one |

No social buttons in v1. Autofill attributes are set (`autocomplete="name"`, `"email"`, `"tel"`, `"new-password"`, `"current-password"`) so phones fill the form.

### 4.2 My account `/account`

| Part | Content |
| --- | --- |
| Header | "Hi, Brian" and tabs: Bookings, Profile |
| Bookings tab | Upcoming first. Each row is a card: event photo, title, date, seats, total, status badge, and buttons "View tickets" (confirmed), "Pay now" with the countdown (pending), "Cancel" (confirmed and not yet started). Past bookings are collapsed under "Past bookings" |
| Booking detail `/account/bookings/{ref}` | Reference, event, seats, price per seat, discount, total, M-Pesa receipt, payment status, timeline (created, paid, tickets issued, checked in), cancellation tier and refund amount if cancelled, link to Support with the reference filled in |
| Profile tab | Name, email, phone, change password, newsletter opt-in toggle, "Request account deletion" with explanatory text |
| Empty state | "You haven't booked anything yet." with a button to Events |

### 4.3 Booking `/book/{slug}`

The prototype's pop-up becomes a normal page with a stepper (Seats, Pay, Ticket).

| Zone | Content |
| --- | --- |
| Left column (desktop) | Event summary card: photo, title, date, meeting point, price per seat |
| Right column | **Step 1 Seats.** Seat picker 1 to 5 with "3 seats left" when relevant. Promo code field with an Apply button and the result message. If the event is 18+, a required checkbox "I confirm everyone in my group is 18 or older". **Summary** lines: seats times price, discount, total in large type. **Phone** field prefilled with the account phone, helper "This number gets the M-Pesa prompt. It can be different from your account number." Primary button "Pay KES 7,000 with M-Pesa" with the live total in the label |
| Mobile | The summary card collapses into a one-line header with an expand arrow; the primary button sits in the sticky bottom bar |

Pressing the button creates the booking and its 10-minute hold and goes to the pay page.

### 4.4 Payment `/pay/{ref}`

One screen with five states, switched by the server each time the status is polled. The same URL shows the right state after a refresh or a return from another app.

| State | What the member sees | Actions |
| --- | --- | --- |
| Waiting for the phone | Phone icon with a gentle pulse, "Check your phone", "Enter your M-Pesa PIN to pay KES 7,000 to Kisumu Social Adventures", the number it was sent to (masked, ending 678), the hold countdown, the booking reference | "Didn't get the prompt?" reveals: wait a minute, check airtime and network, or change the number and resend |
| Success | Green check, "Payment received", M-Pesa receipt, "Your tickets are ready" | Primary "View my tickets"; the page also emails them |
| Failed or cancelled | Warning icon and the plain reason from the PRD table, for example "You cancelled the payment. Nothing was charged" | Primary "Try again" (while the hold lasts), secondary "Change number" |
| Taking long | After 2 minutes: "We haven't heard back from M-Pesa yet. If you were charged, don't pay again" | "Check again" and "Report a problem" with receipt field prefilled |
| Hold expired | Clock icon, "Your seats were released" | "Book again" if seats remain; if money arrived late the member sees "We received your payment after the hold ended. We are confirming it and will email you" |

The page never says "payment successful" until the server has proof; it says "Waiting for confirmation" instead.

### 4.5 Tickets `/tickets/{ref}`

| Part | Content |
| --- | --- |
| Booking header | Event title, date, meeting point, booking reference, the member's name |
| Ticket cards | One QR ticket card per seat (spec in 2.6), "Ticket 1 of 3". On mobile they swipe sideways, on desktop they stack two across |
| Buttons | "Download image" for each ticket, "Print", "Email these tickets to me" |
| Notes | "Show this QR code at the meeting point. Screenshots work. Each code works once". Brightness hint: "Turn your screen brightness up when scanning" |
| State changes | A used ticket shows a grey "Checked in at 3:42 PM" chip; a cancelled or refunded booking shows a danger banner and the QR is hidden |

### 4.6 Door staff scanner `/staff/scan`

| Zone | Content |
| --- | --- |
| Top | Event chooser (only assigned events), live counter "38 of 50 checked in" |
| Camera | Square viewfinder with a guide frame, "Point the camera at the QR code", torch toggle where the browser supports it |
| Result panel | Full-width block, 3 seconds then auto-clears. **Valid:** green, big check, holder name, seat "2 of 3", booking reference. **Already used:** amber, "Used at 3:42 PM by Mercy". **Invalid:** red cross, "Not a valid ticket". **Wrong event:** red, names the correct event. **No connection:** grey, "No connection. Not checked in". Sound and vibration on each result, with a mute toggle |
| Manual search | A field for name, phone or reference, with a result list and a "Mark as checked in" button for each ticket |
| Rules | Large text (at least 20 px) in results, high-contrast colours that also differ by icon and word |

### 4.7 Admin dashboard `/admin`

Admin screens prioritise clarity and speed over decoration: the same fonts and tokens, a left sidebar on desktop (a top menu on mobile), and tables that turn into cards below 768 px.

| Screen | Content |
| --- | --- |
| Dashboard | Cards: upcoming events with seats sold and money collected, items needing attention (flagged payments, needs-refund bookings, open payment reports), today's check-ins. The prototype's hard-coded numbers (142 bookings, KES 497,000, 38 of 50) are removed |
| Events list | Table: title, category, date, price, seats booked of capacity, status, actions (Edit, Duplicate, View bookings, Cancel). Button "New event" |
| Event form | Title, slug (auto, editable), category, trip checkbox, 18+ checkbox, date and time, location, meeting point, price, capacity, cancellation cut-offs if different from the default, description, included list (add and remove rows), what to bring list, cover photo with focal point picker, gallery photos, status (draft, published). Save as draft and Publish buttons. A preview link |
| Bookings | Filters (event, status, date, search by name, phone, reference, receipt), table with reference, member, event, seats, total, status, receipt, and a detail drawer with the actions Mark refunded, Cancel, Manually confirm from receipt. Export CSV |
| Guest list | Per event, with checked-in column and CSV export |
| Payments | Table with status, amount, receipt, phone (masked), result description; flagged ones on top with a resolve action and a required note |
| Payment reports | The Support form submissions with the matched payment shown beside the report and a resolve action |
| Gallery | Album list, create album, drag to reorder photos, set cover, hide, delete, multi-file upload with progress and alt text field |
| Lodges | Cards with name, location, price from, photo, description, featured toggle |
| Promo codes | Code, type (percent or fixed), value, valid from and to, maximum uses, used count, event limit, active toggle |
| FAQ and settings | FAQ questions and order, hold minutes, maximum seats, low-seats threshold, contact details |
| Users | Search, role change, deactivate, with a confirm dialog |
| Audit log | Read-only table: time, who, action, target, details |

Every destructive or money action uses the confirm dialog from 2.5 and writes to the audit log.

## 5. Responsive behaviour, accessibility, states and performance

### 5.1 Responsive rules

| Width | Layout |
| --- | --- |
| 360 to 639 | One column. Sticky bottom bar on event and booking pages. Full-width buttons. Menu panel. Tables become cards |
| 640 to 767 | Still one column for content, two for photo grids, gutters 24 px |
| 768 to 1023 | Two-column card grids, header links still behind the menu button, side-by-side form and summary where it fits |
| 1024 to 1279 | Full header, three-column grids, sticky booking card, admin sidebar |
| 1280 and up | Content capped at 1280 px and centred |

Test widths: 360, 390, 768, 1024, 1440. Landscape phones and 200 percent browser zoom must not hide any button or cause sideways scrolling. The hero uses `min-height` in `svh` units, not a fixed height, so the browser toolbars do not cut it.

### 5.2 Accessibility checklist (target WCAG 2.1 AA)

- [ ] Every page has one H1 and headings in order; landmarks `header`, `nav`, `main`, `footer`.
- [ ] A "Skip to main content" link is the first focusable item.
- [ ] Every control works with the keyboard alone, in a logical order, with a visible focus ring.
- [ ] Colour contrast meets the table in 1.3; status is never shown by colour alone.
- [ ] Every image has meaningful alt text or an empty alt when decorative.
- [ ] Form fields have labels, errors are announced (`role="alert"` on the summary), and focus moves to the first error.
- [ ] Live changes (payment status, countdown, toasts) use `aria-live="polite"`; the countdown announces only at 5, 2 and 1 minutes and at zero, not every second.
- [ ] Dialogs and the lightbox trap focus, close with Escape and return focus to the opener.
- [ ] The hero video has no sound, no essential information, and stops under `prefers-reduced-motion`.
- [ ] Tap targets are at least 44 by 44 px, with 8 px between them.
- [ ] The page works at 200 percent zoom and with the text size increased in the phone's settings.
- [ ] Language is set (`lang="en"`), and Swahili phrases carry `lang="sw"`.
- [ ] Links say where they go ("See photos from Kit Mikayi", not "click here").
- [ ] QR tickets have a text fallback (reference and ticket number) for people who cannot scan.

### 5.3 Loading, empty and error states

| Place | Loading | Empty | Error |
| --- | --- | --- | --- |
| Event lists | Full HTML, no spinner | "No events match that" | Standard error page |
| Photos | Soft `--primary-50` block at the right aspect ratio until the image arrives, so nothing jumps | "Photos coming soon" | Broken image replaced by the block with the logo mark |
| Pay page polling | The waiting state itself | n/a | "We can't reach the server. Keep this page open; we will keep trying" |
| Scanner | Camera permission prompt explained in a sentence before it appears | "No events assigned to you. Ask an admin" | Camera blocked: steps to allow it, plus the manual search |
| Admin tables | Skeleton rows | "Nothing here yet" with the create button | Inline alert with a Retry button |
| Forms | Button loading state | n/a | Field errors plus the summary; server errors keep what the person typed |

### 5.4 Microcopy for money and tickets

These strings are fixed so they stay consistent across the site, emails and the admin area.

| Moment | Text |
| --- | --- |
| Booking button | Pay KES 7,000 with M-Pesa |
| Hold notice | Your seats are held for 10 minutes while you pay |
| Prompt sent | Check your phone and enter your M-Pesa PIN |
| Success | Payment received. Your tickets are ready |
| Cancelled on phone | You cancelled the payment. Nothing was charged |
| Wrong PIN | The PIN was wrong. Nothing was charged. Try again |
| Low balance | Not enough M-Pesa balance. Top up and try again |
| Unreachable | We couldn't reach your phone. Check your network and try again |
| Unknown | We haven't heard back from M-Pesa yet. If you were charged, don't pay again, we will confirm it |
| Hold ended | Your seats were released because the hold ended |
| Sold out | Sold out |
| Cancellation confirm | Cancel booking KSA-7K3M9P? You will get KES 3,500 back to M-Pesa within 3 working days (days to be set by the club) |
| Ticket used | This ticket was already used at 3:42 PM |

The refund timing sentence is a placeholder: the club decides how fast it pays refunds and the site only states what it can keep.

### 5.5 Motion

Page elements fade in over 150 ms, the accordion and lightbox animate over 200 ms, the pay page pulse runs at most 3 seconds and then stays still, and nothing moves for people who ask for reduced motion.

### 5.6 Performance budget

| Item | Budget |
| --- | --- |
| HTML per page | Under 60 KB compressed |
| CSS | One file under 40 KB compressed |
| JavaScript | Under 30 KB compressed on public pages; the scanner library only loads on the scanner page |
| Fonts | Two families, WOFF2, a maximum of four files, preloaded for the heading font |
| Images above the fold | One image, under 120 KB, with `fetchpriority="high"` |
| Hero video | Under 4 MB, never loaded when Data Saver or reduced motion is on |
| Largest Contentful Paint | Under 2.5 s on throttled 4G |
| Layout shift | Under 0.1: every image and embed has width and height |
| Interaction delay | Under 200 ms |

These are targets set from common web performance guidance, not measured results. They are checked with Lighthouse and a real phone before launch (Implementation Plan, section 3).

---

## 6. Lipa Mdogo Mdogo, Credits & Countdown UI Specifications (Implemented)

### 6.1 Status Badges
| Status | Badge Color | Label | Context |
| --- | --- | --- | --- |
| `confirmed` | Green (`bg-emerald-50 text-emerald-700 border-emerald-200`) | Confirmed | Fully paid; valid tickets and QR codes issued |
| `reserved` | Amber (`bg-amber-50 text-amber-700 border-amber-200`) | Reserved (Deposit Paid) | Seat held; awaiting full balance payment; NO QR code |
| `pending_payment` | Yellow (`bg-yellow-50 text-yellow-700 border-yellow-200`) | Pending Payment | 10-minute hold active |
| `forfeited` | Slate (`bg-slate-100 text-slate-700 border-slate-300`) | Forfeited (Credit Issued) | Deadline passed; converted to carry-forward credit |
| `cancelled` | Red (`bg-red-50 text-red-700 border-red-200`) | Cancelled | Cancelled by member or admin |
| `needs_refund` | Orange (`bg-orange-50 text-orange-700 border-orange-200`) | Needs Refund | Late payment oversell; queued for admin refund |

### 6.2 Booking Form (Lipa Mdogo Mdogo Selection)
- **Plan Selector**: Radio button cards comparing "Pay in full" vs "Pay in instalments (Lipa Mdogo Mdogo)".
- **Deposit Breakdown**: Displays required 50% deposit (`KES X`), remaining balance (`KES Y`), and balance due deadline date.
- **Credit Application**: When user has active credits, displays a toggle with available credit balance; deducting credit updates the payable balance in real-time.
- **Age Confirmation & Terms**: Checkbox confirming age 20+ and acceptance of Membership Terms & Conditions with direct link to `/terms`.

### 6.3 Account Dashboard & Credit Wallet
- **Credit Balance Banner**: Prominently displays the total active carry-forward credit balance in KES with an explanatory tooltip ("Usable on any upcoming adventure within 90 days of issue").
- **Reserved Booking Card**: Displays a progress bar showing paid amount vs total price, days/hours remaining until balance deadline, and a primary action button "Pay Balance (KES X)".
- **Cancellation Action**:
  - Events > 48 hours away: "Cancel Booking (Eligible for 90-day Carry-Forward Credit)".
  - Events < 48 hours away: "Cancel Booking (Non-refundable per Section 5)".

### 6.4 Event Departure Countdown Component
- **Visual Design**: Amber/emerald pill badge with clock icon placed prominently on event cards and event detail hero sections.
- **Time Display**: Formats remaining time as `Xd Xh Xm Xs` in East Africa Time (`Africa/Nairobi`).
- **State Transition**: When countdown reaches 0 seconds while the event is ongoing, the element transitions to an emerald badge reading `Happening now` with a pulsing live indicator.
- **Server-Side Render**: Default server-rendered values prevent layout shift while JavaScript hydration starts the interval timer.

### 6.5 Admin Management Screens
- **Reserved Bookings Queue (`/admin/reserved`)**: Displays all bookings currently in `reserved` status, showing user details, paid amount, remaining balance, and deadline countdown.
- **Attention Exceptions Queue (`/admin/attention`)**: Surfaces flagged payments, amount mismatches, payments received on forfeited bookings, and `needs_refund` items with one-click actions:
  - Reinstate Booking (re-holds seat if available)
  - Issue Carry-Forward Credit
  - Process Cash Refund
- **Event Controls**: Checkboxes for "Allow Lipa Mdogo Mdogo", "Show Departure Countdown", and custom "Balance Due Deadline".
