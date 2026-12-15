package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/term"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "admin":
		if len(os.Args) < 3 {
			printUsage()
			os.Exit(1)
		}
		switch os.Args[2] {
		case "create":
			handleAdminCreate(os.Args[3:])
		default:
			printUsage()
			os.Exit(1)
		}
	case "email-preview":
		handleEmailPreview(os.Args[2:])
	case "ticket-preview":
		handleTicketPreview(os.Args[2:])
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`Kisumu Social Adventures (KSA) CLI

Usage:
  ksa <command> [subcommand] [flags]

Commands:
  admin create    Create an administrator account
    --email       Admin email address (required)
    --name        Admin full name (default: "System Administrator")
    --phone       Admin phone number (optional, e.g. 0712345678)
    --force       Force creation even if an active admin already exists
  ksa email-preview --out /tmp/ksa-email.html   (dev-only: writes booking_confirmed HTML preview)
  ksa ticket-preview --out /tmp/ksa-ticket.png (dev-only: writes sample ticket PNG)
`)
}

func handleEmailPreview(args []string) {
	fs := flag.NewFlagSet("email-preview", flag.ExitOnError)
	outPath := fs.String("out", "booking-confirmed-preview.html", "Output HTML file path")
	kind := fs.String("kind", "booking_confirmed", "Email kind: booking_confirmed, event_reminder, verify_email, role_changed_target, or role_changed_admin")
	_ = fs.Parse(args)

	if strings.EqualFold(os.Getenv("APP_ENV"), "production") {
		log.Fatal("email-preview is disabled when APP_ENV=production")
	}

	var htmlBody string
	var err error
	switch *kind {
	case "event_reminder":
		_, _, htmlBody, err = notify.RenderEventReminderEmailForPreview(map[string]any{
			"reference":     "KSA-W9MKLV",
			"first_name":    "Austine",
			"event_title":   "Dunga Sunset Cruise",
			"event_date":    "Mon 07 Dec 2026 at 4:33 PM (Nairobi time)",
			"venue":         "Kisumu",
			"meeting_point": "Dunga Pier Main Gate",
			"support_phone": "0714 434 805",
			"ticket_nos":    []string{"KSA-W9MKLV-1", "KSA-W9MKLV-2"},
			"tickets_url":   "https://kisumusocialadventures.co.ke/tickets/KSA-W9MKLV",
		})
	case "verify_email":
		_, _, htmlBody, err = notify.RenderVerifyEmailForPreview(map[string]any{
			"first_name":    "Austine",
			"verify_url":    "https://kisumusocialadventures.co.ke/verify-email?token=PREVIEW_TOKEN",
			"support_phone": "0714 434 805",
		})
	case "role_changed_target", "role_changed_admin":
		_, _, htmlBody, err = notify.RenderRoleChangedEmailForPreview(*kind, map[string]any{
			"target_name":     "Austine Tester",
			"new_role":        "admin",
			"changed_by_name": "KSA Admin",
		})
	default:
		_, _, htmlBody, err = notify.RenderBookingConfirmedEmailForPreview(map[string]any{
			"reference":     "KSA-W9MKLV",
			"event_title":   "Dunga Sunset Cruise",
			"event_date":    "Mon 07 Dec 2026 at 4:33 PM (Nairobi time)",
			"venue":         "Kisumu",
			"meeting_point": "Dunga Pier Main Gate",
			"holder_name":   "Austine Tester",
			"support_phone": "0714 434 805",
			"seats":         2,
			"total_kes":     3998,
			"tickets_url":   "https://kisumusocialadventures.co.ke/tickets/KSA-W9MKLV",
			"tickets": []map[string]any{
				{"seat_no": 1, "code": "PREVIEW_SAMPLE_CODE_1"},
				{"seat_no": 2, "code": "PREVIEW_SAMPLE_CODE_2"},
			},
		})
	}
	if err != nil {
		log.Fatalf("render preview: %v", err)
	}
	if err := os.WriteFile(*outPath, []byte(htmlBody), 0o644); err != nil {
		log.Fatalf("write %s: %v", *outPath, err)
	}
	fmt.Printf("Wrote dev email preview to %s\n", *outPath)
}

func handleTicketPreview(args []string) {
	fs := flag.NewFlagSet("ticket-preview", flag.ExitOnError)
	outPath := fs.String("out", "ticket-preview.png", "Output PNG file path")
	_ = fs.Parse(args)

	if strings.EqualFold(os.Getenv("APP_ENV"), "production") {
		log.Fatal("ticket-preview is disabled when APP_ENV=production")
	}

	loc, _ := time.LoadLocation("Africa/Nairobi")
	start := time.Date(2026, 9, 26, 19, 0, 0, 0, loc)
	end := time.Date(2026, 9, 27, 9, 0, 0, 0, loc)
	pngBytes, err := tickets.RenderTicketPNG(tickets.TicketPNGData{
		Reference:     "KSA-1401-QH",
		SeatNo:        1,
		TotalSeats:    1,
		EventTitle:    "Kisumu Night Out",
		StartsAt:      start,
		EndsAt:        &end,
		Venue:         "Private Own Compound Near The Lake",
		MeetingPoint:  "Dunga Hill Camp Main Gate",
		HolderName:    "Austine KSA",
		UnitPriceKes:  1999,
		TotalKes:      1999,
		PaidKes:       1999,
		StatusLabel:   "PAID - VALID",
		QRCodeContent: "KSA-PREVIEW-QR-001",
		PurchasedAt:   time.Date(2026, 9, 17, 12, 0, 0, 0, loc),
		SupportPhone:  "0714 434 805",
	})
	if err != nil {
		log.Fatalf("render ticket preview: %v", err)
	}
	if err := os.WriteFile(*outPath, pngBytes, 0o644); err != nil {
		log.Fatalf("write ticket preview: %v", err)
	}
	fmt.Printf("Wrote dev ticket preview to %s\n", *outPath)
}

func handleAdminCreate(args []string) {
	fs := flag.NewFlagSet("admin create", flag.ExitOnError)
	emailFlag := fs.String("email", "", "Admin email address (required)")
	nameFlag := fs.String("name", "System Administrator", "Admin full name")
	phoneFlag := fs.String("phone", "", "Admin phone number")
	forceFlag := fs.Bool("force", false, "Force create even if an admin already exists")
	passwordFlag := fs.String("password", "", "Direct password (for automated scripting only; omit to prompt without echo)")

	if err := fs.Parse(args); err != nil {
		log.Fatalf("Error parsing flags: %v", err)
	}

	email := strings.TrimSpace(strings.ToLower(*emailFlag))
	if email == "" || !strings.Contains(email, "@") {
		log.Fatalf("Error: A valid --email is required.")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	ctx := context.Background()
	database, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer database.Close()

	// 1. Check if admin already exists
	var adminCount int64
	err = database.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM users WHERE role = 'admin' AND is_active = true").Scan(&adminCount)
	if err != nil {
		log.Fatalf("Failed to check existing admins: %v", err)
	}

	if adminCount > 0 && !*forceFlag {
		log.Fatalf("Error: An active administrator already exists in the system (%d found). Use --force to proceed.", adminCount)
	}

	// 2. Check if user with this email already exists
	existingUser, err := database.Queries.GetUserByEmail(ctx, email)
	if err == nil && existingUser.ID != uuid.Nil {
		if !*forceFlag {
			log.Fatalf("Error: User with email %s already exists. Use --force to update role to admin.", email)
		}
	}

	// 3. Read password (no echo)
	var password string
	if *passwordFlag != "" {
		password = *passwordFlag
	} else {
		password = promptPasswordWithConfirm()
	}

	if len(password) < 8 {
		log.Fatalf("Error: Password must be at least 8 characters long.")
	}

	// 4. Hash password with argon2id
	passwordHash, err := auth.HashPassword(password)
	if err != nil {
		log.Fatalf("Failed to hash password: %v", err)
	}

	phoneStr := strings.TrimSpace(*phoneFlag)
	if phoneStr == "" {
		if !term.IsTerminal(int(syscall.Stdin)) {
			// Automated/non-interactive default
			phoneStr = "0700000000"
		} else {
			fmt.Print("Enter admin Kenyan phone number (e.g. 0712345678): ")
			scanner := bufio.NewScanner(os.Stdin)
			if scanner.Scan() {
				phoneStr = strings.TrimSpace(scanner.Text())
			}
		}
	}

	normPhone, err := auth.NormalizePhone(phoneStr)
	if err != nil {
		log.Fatalf("Invalid phone format: %v", err)
	}
	phonePtr := &normPhone

	now := time.Now()

	var adminID uuid.UUID

	// Check if updating existing user or creating new
	if existingUser.ID != uuid.Nil {
		_, err = database.Pool.Exec(ctx, `
			UPDATE users 
			SET role = 'admin', password_hash = $1, is_active = true, updated_at = now() 
			WHERE id = $2`, passwordHash, existingUser.ID)
		if err != nil {
			log.Fatalf("Failed to update existing user to admin: %v", err)
		}
		adminID = existingUser.ID
		fmt.Printf("Updated existing user %s to admin role.\n", email)
	} else {
		newUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
			FullName:        *nameFlag,
			Email:           email,
			Phone:           phonePtr,
			PasswordHash:    passwordHash,
			Role:            "admin",
			TermsAcceptedAt: now,
			NewsletterOptIn: false,
		})
		if err != nil {
			log.Fatalf("Failed to create admin user: %v", err)
		}
		adminID = newUser.ID
		fmt.Printf("Created new administrator: %s (ID: %s)\n", newUser.Email, newUser.ID)
	}

	// 5. Write audit_log row
	auditService := audit.NewService(database.Queries)
	err = auditService.Log(ctx, &adminID, "admin", "admin_created", "users", adminID.String(), nil, map[string]any{
		"email":  email,
		"role":   "admin",
		"forced": *forceFlag,
	}, "127.0.0.1")
	if err != nil {
		log.Printf("Warning: Admin created but audit log failed: %v", err)
	} else {
		fmt.Println("Audit log entry recorded.")
	}
}

func promptPasswordWithConfirm() string {
	fd := int(syscall.Stdin)
	if !term.IsTerminal(fd) {
		// Non-terminal fallback (e.g. piped stdin)
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			return strings.TrimSpace(scanner.Text())
		}
		log.Fatalf("Failed to read password from stdin")
	}

	for {
		fmt.Print("Enter admin password: ")
		bytePassword, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			log.Fatalf("Error reading password: %v", err)
		}
		pass := string(bytePassword)
		if len(pass) < 8 {
			fmt.Println("Password must be at least 8 characters. Please try again.")
			continue
		}

		fmt.Print("Confirm admin password: ")
		byteConfirm, err := term.ReadPassword(fd)
		fmt.Println()
		if err != nil {
			log.Fatalf("Error reading password confirmation: %v", err)
		}
		confirm := string(byteConfirm)

		if pass != confirm {
			fmt.Println("Passwords do not match. Please try again.")
			continue
		}

		return pass
	}
}
