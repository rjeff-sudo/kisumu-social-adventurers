package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/booking"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/config"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/gallery"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/jobs"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/notify"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/payments"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/support"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/tickets"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load configuration", slog.Any("error", err))
		os.Exit(1)
	}

	if cfg.MpesaSecretHook != "" {
		httpx.RegisterRedactedSecret(cfg.MpesaSecretHook)
	}
	if cfg.EmailAPIKey != "" {
		httpx.RegisterRedactedSecret(cfg.EmailAPIKey)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Connect DB
	database, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", slog.Any("error", err))
		os.Exit(1)
	}
	defer database.Close()
	logger.Info("connected to database successfully")

	// 2. Initialize Web Engine
	tmplDir := "internal/web/templates"
	if _, err := os.Stat(tmplDir); os.IsNotExist(err) {
		tmplDir = filepath.Join("..", tmplDir)
	}
	engine, err := web.NewEngine(tmplDir, cfg.AppEnv == "development")
	if err != nil {
		logger.Error("failed to initialize template engine", slog.Any("error", err))
		os.Exit(1)
	}
	engine.SetSupportPhoneLoader(func(ctx context.Context) string {
		return db.ReadSupportPhone(ctx, database.Queries)
	})

	// 3. Initialize Services and Handlers
	authSvc := auth.NewService(database.Queries, cfg.CookieName, cfg.AppEnv == "production")
	auditSvc := audit.NewService(database.Queries)
	notifySvc := notify.NewService(database.Queries, cfg)
	notifySvc.StartWorker(ctx, 5*time.Second)

	authHandler := auth.NewHandler(authSvc, database, engine, notifySvc, cfg.AppBaseURL)

	eventsHandler := events.NewHandler(database.Queries, engine)
	darajaClient := payments.NewDarajaClient(cfg)
	paymentProcessor := payments.NewProcessor(cfg, database, auditSvc, notifySvc)
	webhookHandler := payments.NewWebhookHandler(cfg, database, auditSvc, notifySvc)

	bookingSvc := booking.NewService(database)
	bookingHandler := booking.NewHandler(bookingSvc, database, engine, darajaClient, auditSvc, notifySvc)

	ticketsHandler := tickets.NewHandler(database, engine, auditSvc)
	supportHandler := support.NewHandler(database.Queries, engine)
	galleryHandler := gallery.NewHandler(database.Queries, engine)
	adminHandler := admin.NewHandler(database, engine, auditSvc, notifySvc, logger)
	adminHandler.SetAppBaseURL(cfg.AppBaseURL)

	// 4. Background Workers
	workerMgr := jobs.NewWorkerManager(database, darajaClient, paymentProcessor, auditSvc, notifySvc, logger)
	workerMgr.Start(ctx)
	defer workerMgr.Stop()

	// 5. Build Routes
	mux := http.NewServeMux()

	// Health check
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := database.Pool.Ping(r.Context()); err != nil {
			http.Error(w, "Database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	// Static Files
	staticDir := "internal/web/static"
	if _, err := os.Stat(staticDir); os.IsNotExist(err) {
		staticDir = filepath.Join("..", staticDir)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.Dir(staticDir))))
	publicUploadDir := filepath.Join(cfg.UploadDir, "public")
	adminHandler.SetMediaDir(publicUploadDir)
	mux.Handle("GET /media/", http.StripPrefix("/media/", httpx.SafeMediaHandler(publicUploadDir)))

	// Public Pages
	mux.HandleFunc("GET /{$}", eventsHandler.Home)
	mux.HandleFunc("GET /events", eventsHandler.ListEvents)
	mux.HandleFunc("GET /events/{slug}", eventsHandler.EventDetail)
	mux.HandleFunc("GET /trips-and-lodges", eventsHandler.TripsAndLodges)
	mux.HandleFunc("GET /gallery", galleryHandler.ListAlbums)
	mux.HandleFunc("GET /gallery/{slug}", galleryHandler.AlbumDetail)
	mux.HandleFunc("GET /support", supportHandler.Support)
	mux.HandleFunc("POST /support/payment-issue", supportHandler.SubmitPaymentIssue)
	mux.HandleFunc("POST /newsletter", supportHandler.Newsletter)
	mux.HandleFunc("GET /about", supportHandler.About)
	mux.HandleFunc("GET /terms", supportHandler.Terms)
	mux.HandleFunc("GET /privacy", supportHandler.Privacy)

	// Auth Routes
	mux.HandleFunc("GET /register", authHandler.ShowRegister)
	mux.HandleFunc("POST /register", authHandler.SubmitRegister)
	mux.HandleFunc("GET /login", authHandler.ShowLogin)
	mux.HandleFunc("POST /login", authHandler.SubmitLogin)
	mux.HandleFunc("POST /logout", authHandler.Logout)
	mux.HandleFunc("GET /forgot-password", authHandler.ShowForgotPassword)
	mux.HandleFunc("POST /forgot-password", authHandler.SubmitForgotPassword)
	mux.HandleFunc("GET /reset-password", authHandler.ShowResetPassword)
	mux.HandleFunc("POST /reset-password", authHandler.SubmitResetPassword)
	mux.HandleFunc("GET /verify-email", authHandler.ShowVerifyEmail)
	mux.HandleFunc("POST /verify-email", authHandler.SubmitVerifyEmail)
	mux.HandleFunc("POST /verify-email/resend", auth.RequireAuth(http.HandlerFunc(authHandler.ResendVerifyEmail)).ServeHTTP)

	// Booking & Payments
	mux.HandleFunc("GET /book/{slug}", bookingHandler.ShowBookingForm)
	mux.HandleFunc("POST /book/{slug}", bookingHandler.SubmitBooking)
	mux.HandleFunc("POST /book/{slug}/promo", bookingHandler.CheckPromo)
	mux.HandleFunc("GET /pay/{ref}", bookingHandler.ShowPaymentPage)
	mux.HandleFunc("POST /pay/{ref}/start", bookingHandler.StartPayment)
	mux.HandleFunc("GET /pay/{ref}/status", bookingHandler.PaymentStatus)
	mux.HandleFunc("GET /tickets/{ref}", ticketsHandler.ShowTickets)
	mux.HandleFunc("GET /tickets/{ref}/{seat}/qr.png", ticketsHandler.ServeTicketQR)
	mux.HandleFunc("GET /tickets/{ref}/{seat}/download.png", ticketsHandler.DownloadTicketPNG)

	// Member Account
	mux.HandleFunc("GET /account", bookingHandler.AccountBookings)
	mux.HandleFunc("POST /account/bookings/{ref}/cancel", bookingHandler.CancelBooking)

	// Safaricom Webhook
	mux.HandleFunc("POST /hooks/{secret}/stk", webhookHandler.HandleCallback)

	// Door Staff Scanner
	mux.HandleFunc("GET /staff/scan", ticketsHandler.ShowScannerPage)
	mux.HandleFunc("POST /staff/checkin", ticketsHandler.CheckIn)
	mux.HandleFunc("POST /staff/checkin-ticket", ticketsHandler.CheckInByTicketID)
	mux.HandleFunc("POST /staff/undo-checkin", ticketsHandler.UndoCheckIn)
	mux.HandleFunc("GET /staff/search", ticketsHandler.SearchTickets)

	// Admin Portal
	mux.HandleFunc("GET /admin", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.Dashboard)).ServeHTTP)
	mux.HandleFunc("GET /admin/events", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListEvents)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/new", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowNewEventForm)).ServeHTTP)
	mux.HandleFunc("POST /admin/events", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.CreateEvent)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/guests.csv", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ExportGuestsCSV)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/edit", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowEditEventForm)).ServeHTTP)
	mux.HandleFunc("POST /admin/events/{id}/edit", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.UpdateEvent)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/attendance", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowEventAttendance)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/cancel", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowCancelEventForm)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/postpone", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowPostponeEventForm)).ServeHTTP)
	mux.HandleFunc("GET /admin/events/{id}/photos", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowEventPhotos)).ServeHTTP)
	mux.HandleFunc("POST /admin/events/{id}/photos", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.UploadEventPhotos)).ServeHTTP)
	mux.HandleFunc("POST /admin/events/{id}/photos/{photoID}/delete", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.DeleteEventPhoto)).ServeHTTP)
	mux.HandleFunc("GET /admin/lodges", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListLodges)).ServeHTTP)
	mux.HandleFunc("GET /admin/lodges/new", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowNewLodgeForm)).ServeHTTP)
	mux.HandleFunc("POST /admin/lodges", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.CreateLodge)).ServeHTTP)
	mux.HandleFunc("GET /admin/lodges/{id}/edit", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ShowEditLodgeForm)).ServeHTTP)
	mux.HandleFunc("POST /admin/lodges/{id}", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.UpdateLodge)).ServeHTTP)
	mux.HandleFunc("POST /admin/lodges/{id}/toggle", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ToggleLodgeActive)).ServeHTTP)
	mux.HandleFunc("GET /admin/staff", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListStaff)).ServeHTTP)
	mux.HandleFunc("GET /admin/members", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListMembers)).ServeHTTP)
	mux.HandleFunc("POST /admin/members/{id}/send-verification", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.SendMemberVerification)).ServeHTTP)
	mux.HandleFunc("POST /admin/members/{id}/role", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ChangeMemberRole)).ServeHTTP)
	mux.HandleFunc("POST /admin/staff", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.AddDoorStaff)).ServeHTTP)
	mux.HandleFunc("POST /admin/staff/{id}/assign", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.AssignStaffEvent)).ServeHTTP)
	mux.HandleFunc("POST /admin/staff/{id}/unassign", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.RemoveStaffEvent)).ServeHTTP)
	mux.HandleFunc("POST /admin/staff/{id}/remove", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.RemoveStaffAccess)).ServeHTTP)
	mux.HandleFunc("GET /admin/bookings", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListBookings)).ServeHTTP)
	mux.HandleFunc("GET /admin/reserved", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListReservedBookings)).ServeHTTP)
	mux.HandleFunc("GET /admin/attention", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListAttentionQueue)).ServeHTTP)
	mux.HandleFunc("POST /admin/bookings/{id}/reinstate", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ReinstateBooking)).ServeHTTP)
	mux.HandleFunc("POST /admin/bookings/{id}/transfer", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.TransferBooking)).ServeHTTP)
	mux.HandleFunc("POST /admin/bookings/{id}/refund-void", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.RefundAndVoidBooking)).ServeHTTP)
	mux.HandleFunc("POST /admin/bookings/{id}/override-payment-limit", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.OverridePaymentLimit)).ServeHTTP)
	mux.HandleFunc("POST /admin/refunds/{id}/payout", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.RecordRefundPayout)).ServeHTTP)
	mux.HandleFunc("POST /admin/events/{id}/countdown", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ToggleCountdown)).ServeHTTP)
	mux.HandleFunc("POST /admin/events/{id}/status", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.UpdateEventStatus)).ServeHTTP)
	mux.HandleFunc("POST /admin/payments/{id}/confirm", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ConfirmFlaggedPayment)).ServeHTTP)
	mux.HandleFunc("POST /admin/payments/{id}/reject", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.RejectFlaggedPayment)).ServeHTTP)
	mux.HandleFunc("GET /admin/payments", auth.RequireRole("admin")(http.HandlerFunc(adminHandler.ListPayments)).ServeHTTP)

	// Global Middlewares
	var handler http.Handler = mux
	handler = authSvc.Authenticate(handler)
	handler = httpx.CSRF(cfg.AppEnv == "production")(handler)
	handler = httpx.SecurityHeaders(cfg.AppEnv == "production")(handler)
	handler = httpx.Recoverer(logger)(handler)
	handler = httpx.Logger(logger)(handler)
	handler = httpx.RequestID(handler)

	// 6. Start HTTP Server
	server := &http.Server{
		Addr:         cfg.HTTPAddr,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		logger.Info("starting server", slog.String("addr", cfg.HTTPAddr), slog.String("env", cfg.AppEnv))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", slog.Any("error", err))
			os.Exit(1)
		}
	}()

	// 7. Graceful Shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("shutting down server gracefully...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("server forced to shutdown", slog.Any("error", err))
	}
	logger.Info("server exited cleanly")
}
