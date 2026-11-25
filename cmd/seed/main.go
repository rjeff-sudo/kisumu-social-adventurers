package main

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	if cfg.AppEnv == "production" {
		log.Fatalf("ABORT: cmd/seed cannot be run in production environment (APP_ENV=production)")
	}

	ctx := context.Background()

	database, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database error: %v", err)
	}
	defer database.Close()

	log.Println("Seeding Kisumu Social Adventurers database...")

	// 1. Users
	adminHash, err := auth.HashPassword("Admin1234!")
	if err != nil {
		log.Fatalf("hash admin: %v", err)
	}
	staffHash, err := auth.HashPassword("Staff1234!")
	if err != nil {
		log.Fatalf("hash staff: %v", err)
	}
	memberHash, err := auth.HashPassword("Member1234!")
	if err != nil {
		log.Fatalf("hash member: %v", err)
	}

	phoneAdmin := "254700000001"
	phoneStaff := "254700000002"
	phoneMember := "254712345678"

	adminUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		FullName:     "System Administrator",
		Email:        "admin@kisumusocialadventures.com",
		Phone:        &phoneAdmin,
		PasswordHash: adminHash,
		Role:         "admin",
	})
	if err != nil {
		log.Printf("Create admin (might exist): %v", err)
	} else {
		log.Printf("Seeded Admin: %s (%s)", adminUser.Email, adminUser.Role)
	}

	staffUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		FullName:     "Otieno Akech (Event Staff)",
		Email:        "staff@kisumusocialadventures.com",
		Phone:        &phoneStaff,
		PasswordHash: staffHash,
		Role:         "staff",
	})
	if err != nil {
		log.Printf("Create staff (might exist): %v", err)
	} else {
		log.Printf("Seeded Staff: %s (%s)", staffUser.Email, staffUser.Role)
	}

	memberUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		FullName:     "Zawadi Muthoni",
		Email:        "member@kisumusocialadventures.com",
		Phone:        &phoneMember,
		PasswordHash: memberHash,
		Role:         "member",
	})
	if err != nil {
		log.Printf("Create member (might exist): %v", err)
	} else {
		log.Printf("Seeded Member: %s (%s)", memberUser.Email, memberUser.Role)
	}

	// 2. Events
	now := time.Now().UTC()
	events := []struct {
		slug         string
		title        string
		category     string
		isTrip       bool
		isAdultOnly  bool
		description  string
		included     []string
		toBring      []string
		location     string
		meeting      string
		startsInDays int
		priceKes     int32
		capacity     int32
		coverKey     string
	}{
		{
			slug:         "lake-victoria-sunset-cruise",
			title:        "Lake Victoria Sunset Boat Cruise & Dinner",
			category:     "social",
			isTrip:       false,
			isAdultOnly:  false,
			description:  "Experience the world's second-largest freshwater lake as dusk falls. Enjoy a 2-hour luxury twin-engine pontoon cruise with a live acoustic guitar performance, chilled beverages, and a lakeside fresh tilapia dinner at Dunga Beach.",
			included:     []string{"Boat cruise & life jackets", "Fresh tilapia or vegetarian buffet", "1 welcome drink", "Professional guide & boat captain"},
			toBring:      []string{"Warm evening jacket or windbreaker", "Camera or smartphone", "Sunglasses", "Bug repellent spray"},
			location:     "Dunga Beach & Hill, Kisumu",
			meeting:      "Dunga Beach Pier Gate 2 at 3:30 PM",
			startsInDays: 5,
			priceKes:     3500,
			capacity:     40,
			coverKey:     "/static/media/lake-cruise.jpg",
		},
		{
			slug:         "kit-mikayi-cultural-rock-expedition",
			title:        "Kit Mikayi Cultural Rock Climbing & Cave Expedition",
			category:     "adventure",
			isTrip:       false,
			isAdultOnly:  false,
			description:  "Trek up the mythical weeping rock of Kit Mikayi in Seme. Discover ancient folklore from local elders, navigate stone corridors, scramble natural boulders, and soak in panoramic viewpoints across the Winam Gulf.",
			included:     []string{"Round-trip transport from Kisumu CBD", "Community sanctuary fees", "Experienced mountaineering guide", "Packed energy snacks & fresh fruit"},
			toBring:      []string{"Sturdy hiking shoes with solid grip", "At least 2 litres of drinking water", "Sun hat and SPF sunscreen", "Light breathable outdoor clothing"},
			location:     "Seme, Kisumu County",
			meeting:      "Kisumu Central Square (Opposite Town Hall) at 6:45 AM",
			startsInDays: 10,
			priceKes:     2200,
			capacity:     28,
			coverKey:     "/static/media/kit-mikayi.jpg",
		},
		{
			slug:         "maasai-mara-weekend-safari-extravaganza",
			title:        "Maasai Mara 3-Day Wildlife Safari & Campfire",
			category:     "safari",
			isTrip:       true,
			isAdultOnly:  false,
			description:  "An exhilarating 3-day bush safari through the legendary Maasai Mara National Reserve. Game drives with high chances of Big Five sightings, luxury eco-tented lodging, campfire stories, and sunrise savannah breakfasts.",
			included:     []string{"4x4 Land Cruiser pop-up roof safari", "2 nights full-board tented camp", "All reserve conservation fees", "Certified safari naturalist guide"},
			toBring:      []string{"Binoculars", "Neutral-coloured safari attire", "Valid National ID or Passport", "Power bank and spare memory cards"},
			location:     "Maasai Mara National Reserve",
			meeting:      "Kisumu International Airport departures at 6:00 AM",
			startsInDays: 18,
			priceKes:     18500,
			capacity:     16,
			coverKey:     "/static/media/mara-safari.jpg",
		},
		{
			slug:         "hippo-point-nature-photography-trail",
			title:        "Hippo Point Nature Walk & Sunset Photography",
			category:     "adventure",
			isTrip:       false,
			isAdultOnly:  false,
			description:  "Join professional photographers and local conservationists along the Hippo Point shoreline trail. Capture waterfowl, majestic hippos at golden hour, and fishermen casting nets across Lake Victoria.",
			included:     []string{"Photography tips & mentor guide", "Shoreline access fee", "Chilled refreshments"},
			toBring:      []string{"Camera or phone with good zoom", "Comfortable walking shoes", "Sun visor"},
			location:     "Hippo Point, Kisumu",
			meeting:      "Hippo Point Parking Lot at 4:00 PM",
			startsInDays: 12,
			priceKes:     1500,
			capacity:     25,
			coverKey:     "/static/media/hippo-point.jpg",
		},
		{
			slug:         "seme-campsite-stargazing-retreat",
			title:        "Seme Wilderness Camping & Astronomy Night",
			category:     "adventure",
			isTrip:       true,
			isAdultOnly:  true,
			description:  "Camp under the pristine unpolluted night skies of rural Seme. Includes telescope viewing sessions, barbecue dinner around the bonfire, acoustic jams, and peaceful morning yoga overlooking the hills.",
			included:     []string{"Dome tent with foam mattress & sleeping bag", "BBQ dinner & cooked breakfast", "Guided telescope stargazing", "Campground security & fire"},
			toBring:      []string{"Warm overnight hoodie and socks", "Personal toiletries & flashlight", "Outdoor blanket or camp chair"},
			location:     "Seme Foothills Campsite",
			meeting:      "Ahero Junction Bus Bay at 2:00 PM",
			startsInDays: 24,
			priceKes:     5500,
			capacity:     20,
			coverKey:     "/static/media/seme-campsite.jpg",
		},
	}

	for _, e := range events {
		startsAt := now.Add(time.Duration(e.startsInDays*24) * time.Hour)
		cover := e.coverKey
		createdEvt, err := database.Queries.CreateEvent(ctx, gen.CreateEventParams{
			Slug:         e.slug,
			Title:        e.title,
			Category:     e.category,
			IsTrip:       e.isTrip,
			IsAdultOnly:  e.isAdultOnly,
			Description:  e.description,
			Included:     e.included,
			ToBring:      e.toBring,
			LocationName: e.location,
			MeetingPoint: e.meeting,
			StartsAt:     startsAt,
			PriceKes:     e.priceKes,
			Capacity:     e.capacity,
			Status:           "published",
			CoverKey:         &cover,
			CoverAlt:         e.title,
			CreatedBy:        pgtype.UUID{Bytes: adminUser.ID, Valid: true},
			AllowInstalments: e.isTrip || e.priceKes >= 2000,
			ShowCountdown:    true,
		})
		if err != nil {
			log.Printf("Create event '%s' (might exist): %v", e.title, err)
		} else {
			log.Printf("Seeded Event: %s (KES %d)", createdEvt.Title, createdEvt.PriceKes)

			// Assign staff
			if staffUser.ID != [16]byte{} {
				_ = database.Queries.AssignEventStaff(ctx, gen.AssignEventStaffParams{
					EventID: createdEvt.ID,
					UserID:  staffUser.ID,
				})
			}
		}
	}

	// 3. Lodges
	lodges := []struct {
		slug       string
		name       string
		location   string
		desc       string
		amenities  []string
		priceFrom  int32
		imageKey   string
		isFeatured bool
	}{
		{
			slug:       "sunset-lounge-resort",
			name:       "Sunset Bay Resort & Suites",
			location:   "Dunga, Kisumu",
			desc:       "Waterfront boutique resort offering direct panoramic views of Lake Victoria, private lakeside chalets, infinity pool, and fresh fish cuisine.",
			amenities:  []string{"Lake View Pool", "High-speed Wi-Fi", "Lakeside Bar & Grill", "Boat Dock", "Air Conditioning"},
			priceFrom:  9500,
			imageKey:   "/static/media/sunset-lounge.jpg",
			isFeatured: true,
		},
		{
			slug:       "rondo-retreat-centre",
			name:       "Rondo Retreat Centre",
			location:   "Kakamega Rainforest",
			desc:       "Historic eco-lodge nestled inside the Kakamega tropical rainforest. Tranquil manicured gardens, monkey and bird watching directly from your cottage porch.",
			amenities:  []string{"Rainforest Canopy Trail Access", "Organic Farm-to-Table Meals", "Fireplace Lounges", "Bird Watching Tower"},
			priceFrom:  7800,
			imageKey:   "/static/media/rondo-retreat.jpg",
			isFeatured: true,
		},
		{
			slug:       "seme-campsite-lodge",
			name:       "Seme Rocks Eco Lodge & Tents",
			location:   "Seme, Kisumu",
			desc:       "Rustic stone cottages and luxury safari tents built into the natural granite boulders of Seme. Spectacular sunset views over the gulf.",
			amenities:  []string{"Rock Scramble Trails", "Bonfire Pits", "Locally-sourced Dining", "Solar Showers"},
			priceFrom:  6200,
			imageKey:   "/static/media/seme-campsite.jpg",
			isFeatured: false,
		},
	}

	for idx, l := range lodges {
		price := l.priceFrom
		img := l.imageKey
		_, err := database.Queries.CreateLodge(ctx, gen.CreateLodgeParams{
			Slug:         l.slug,
			Name:         l.name,
			Location:     l.location,
			Description:  l.desc,
			Amenities:    l.amenities,
			PriceFromKes: &price,
			ImageKey:     &img,
			ImageAlt:     l.name,
			IsFeatured:   l.isFeatured,
			IsActive:     true,
			SortOrder:    int32(idx + 1),
		})
		if err != nil {
			log.Printf("Create lodge '%s': %v", l.name, err)
		} else {
			log.Printf("Seeded Lodge: %s", l.name)
		}
	}

	// 4. Promo Codes
	promos := []struct {
		code  string
		kind  string
		value int32
		note  string
	}{
		{code: "ADVENTURE10", kind: "percent", value: 10, note: "10% off launch discount"},
		{code: "KARIBU500", kind: "fixed", value: 500, note: "KES 500 discount for new adventurers"},
	}

	for _, p := range promos {
		note := p.note
		maxUses := int32(500)
		_, err := database.Queries.CreatePromoCode(ctx, gen.CreatePromoCodeParams{
			Code:      p.code,
			Kind:      p.kind,
			Value:     p.value,
			EventID:   pgtype.UUID{Valid: false},
			ValidFrom: pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), Valid: true},
			ValidTo:   pgtype.Timestamptz{Time: now.Add(90 * 24 * time.Hour), Valid: true},
			MaxUses:   &maxUses,
			IsActive:  true,
			Note:      &note,
			CreatedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		if err != nil {
			log.Printf("Create promo '%s': %v", p.code, err)
		} else {
			log.Printf("Seeded Promo Code: %s", p.code)
		}
	}

	// 5. FAQs aligned with KSA Membership Terms & Conditions
	faqs := []struct {
		q string
		a string
	}{
		{
			q: "What is the membership age requirement?",
			a: "Membership in Kisumu Social Adventures is open to individuals aged 20 years and above. All members must confirm they are at least 20 years old during registration, and carry a valid national ID or passport to events.",
		},
		{
			q: "What is your booking, cancellation and refund policy?",
			a: "Member changes mind: Transfer booking to another person or carry forward to the next event. Member unable to attend: Notify management at least 48 hours before the event. Late cancellation: No transfer or carry-forward. Late for departure: No refund. No-show: Booking forfeited. Event postponed by KSA: Booking remains valid for the new date. Event cancelled by KSA: Full refund. (All transfers and carry-forward arrangements must be confirmed by KSA management. Carry-forward bookings are subject to applicable ticket price differences.)",
		},
		{
			q: "Is there a registration or membership fee to join KSA?",
			a: "Joining the official KSA community is completely free! There are no mandatory membership or registration fees. Access to the official community may require attending a KSA event, booking an upcoming event or purchasing official merchandise.",
		},
		{
			q: "How do event bookings and payments work?",
			a: "Event participation is subject to availability and confirmed booking. Payments must be made through officially communicated KSA payment channels, including automated Safaricom M-Pesa STK push during checkout. Event prices, deadlines and inclusions are communicated before each event.",
		},
		{
			q: "Can I transfer my booking to someone else or a future event?",
			a: "Yes. If you change your mind or are unable to attend, notify KSA management at least 48 hours before the event. You may transfer the booking to another person or carry it forward to the next event (subject to any ticket price differences). Late cancellations within 48 hours are non-transferable.",
		},
		{
			q: "What happens if an event is postponed or cancelled by KSA?",
			a: "If an event is postponed by KSA, your booking remains valid for the new date. If an event is cancelled by KSA, you receive a full 100% refund.",
		},
		{
			q: "What is KSA's photography, videography and media policy?",
			a: "KSA events may be photographed and recorded for official social media, website, and promotional purposes. Members who do not wish to appear in identifiable promotional content must communicate this to management before participating in an event.",
		},
		{
			q: "What happens if M-Pesa deducts money but my booking doesn't confirm immediately?",
			a: "In the rare event of a network delay, our system continues to poll the Safaricom Daraja API. You can also submit your 10-character M-Pesa transaction code in the Report a Payment Issue form below for automated instant reconciliation.",
		},
	}

	for idx, f := range faqs {
		_, err := database.Queries.CreateFaq(ctx, gen.CreateFaqParams{
			Question:    f.q,
			Answer:      f.a,
			SortOrder:   int32(idx + 1),
			IsPublished: true,
		})
		if err != nil {
			log.Printf("Create FAQ %d: %v", idx+1, err)
		}
	}
	log.Printf("Seeded %d FAQs", len(faqs))

	// 6. Photo Albums
	album1, err := database.Queries.CreateAlbum(ctx, gen.CreateAlbumParams{
		Slug:        "lake-victoria-expeditions",
		Title:       "Lake Victoria Sunset Explorations",
		AlbumDate:   pgtype.Date{Time: now.Add(-30 * 24 * time.Hour), Valid: true},
		EventID:     pgtype.UUID{Valid: false},
		IsPublished: true,
	})
	if err == nil {
		p1, _ := database.Queries.CreatePhoto(ctx, gen.CreatePhotoParams{
			AlbumID:    album1.ID,
			FileKey:    "/static/media/gallery-boat-ride.jpg",
			Width:      1200,
			Height:     800,
			AltText:    "Twin engine pontoon boat gliding across Lake Victoria waters",
			SortOrder:  1,
			IsHidden:   false,
			UploadedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		_, _ = database.Queries.CreatePhoto(ctx, gen.CreatePhotoParams{
			AlbumID:    album1.ID,
			FileKey:    "/static/media/gallery-boat-fun.jpg",
			Width:      1200,
			Height:     800,
			AltText:    "Adventurers enjoying lake breeze on the upper deck",
			SortOrder:  2,
			IsHidden:   false,
			UploadedBy: pgtype.UUID{Bytes: adminUser.ID, Valid: true},
		})
		_ = database.Queries.UpdateAlbumCover(ctx, gen.UpdateAlbumCoverParams{
			ID:           album1.ID,
			CoverPhotoID: pgtype.UUID{Bytes: p1.ID, Valid: true},
		})
		log.Printf("Seeded Album: %s", album1.Title)
	}

	log.Println("Database seed completed successfully!")
}
