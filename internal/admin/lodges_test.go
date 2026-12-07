package admin_test

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/admin"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/audit"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/auth"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/db/gen"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/events"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/httpx"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/testutil"
	"github.com/rjeff-sudo/kisumu-social-adventurers/internal/web"
)

func TestWhatsAppPhoneDigits(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"254714434805", "254714434805"},
		{"+254 714-434-805", "254714434805"},
		{"0714 434 805", "254714434805"},
		{"0712345678", "254712345678"},
	}
	for _, tc := range cases {
		if got := db.WhatsAppPhoneDigits(tc.in); got != tc.want {
			t.Errorf("WhatsAppPhoneDigits(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTripsAndLodges_SupportPhoneWhatsAppAndHideWhenEmpty(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)

	// Ensure at least one active lodge exists for rendering.
	_, err := database.Queries.CreateLodge(ctx, gen.CreateLodgeParams{
		Slug:         testutil.NextSlug("wa-lodge"),
		Name:         "Victoria View Camp",
		Location:     "Kisumu",
		Description:  "Lakeside tents",
		Amenities:    []string{"Breakfast"},
		ImageAlt:     "Camp",
		FocalX:       50,
		FocalY:       50,
		IsActive:     true,
		SortOrder:    1,
	})
	if err != nil {
		t.Fatalf("create lodge: %v", err)
	}

	evHandler := events.NewHandler(database.Queries, engine)

	// 1. With support_phone set (including spaces/0-prefix), wa.me link uses digits-only 254 format.
	engine.SetSupportPhoneLoader(func(context.Context) string { return "0714 434 805" })
	recSet := httptest.NewRecorder()
	evHandler.TripsAndLodges(recSet, httptest.NewRequest("GET", "/trips-and-lodges", nil))
	if recSet.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recSet.Code)
	}
	if !strings.Contains(recSet.Body.String(), "https://wa.me/254714434805") {
		t.Errorf("expected wa.me/254714434805 in trips_lodges output")
	}
	if strings.Contains(recSet.Body.String(), "254712345678") {
		t.Errorf("hardcoded 254712345678 must not appear")
	}

	// 2. When support_phone is empty, WhatsApp button is hidden.
	engine.SetSupportPhoneLoader(func(context.Context) string { return "" })
	recEmpty := httptest.NewRecorder()
	evHandler.TripsAndLodges(recEmpty, httptest.NewRequest("GET", "/trips-and-lodges", nil))
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recEmpty.Code)
	}
	if strings.Contains(recEmpty.Body.String(), "https://wa.me/") {
		t.Errorf("expected WhatsApp button to be hidden when support_phone is empty")
	}
}

func TestAdminEvent_IsTripToggle(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := admin.NewHandler(database, engine, auditSvc, nil, nil)
	adminUser := createTestAdminUser(ctx, t, database)

	// Form renders the label "This is a multi-day trip"
	recForm := httptest.NewRecorder()
	h.ShowNewEventForm(recForm, withAdminCtx(httptest.NewRequest("GET", "/admin/events/new", nil), adminUser))
	if recForm.Code != http.StatusOK || !strings.Contains(recForm.Body.String(), "This is a multi-day trip") {
		t.Fatalf("expected event form to render 'This is a multi-day trip' toggle")
	}

	tripSlug := testutil.NextSlug("trip-yes")
	formTrip := url.Values{
		"title":         {"Mara Weekend Trip"},
		"slug":          {tripSlug},
		"category":      {"safari"},
		"price_kes":     {"12000"},
		"capacity":      {"20"},
		"starts_at":     {"2026-12-20T07:00"},
		"status":        {"published"},
		"location_name": {"Maasai Mara"},
		"meeting_point": {"Kisumu CBD"},
		"is_trip":       {"on"},
	}
	reqTrip := withAdminCtx(httptest.NewRequest("POST", "/admin/events", strings.NewReader(formTrip.Encode())), adminUser)
	reqTrip.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTrip := httptest.NewRecorder()
	h.CreateEvent(recTrip, reqTrip)
	if recTrip.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating trip event, got %d (%s)", recTrip.Code, recTrip.Body.String())
	}
	evTrip, err := database.Queries.GetEventBySlug(ctx, tripSlug)
	if err != nil || !evTrip.IsTrip {
		t.Fatalf("expected created event to have IsTrip=true, got %v (err=%v)", evTrip.IsTrip, err)
	}

	daySlug := testutil.NextSlug("trip-no")
	formDay := url.Values{
		"title":         {"Dunga Day Outing"},
		"slug":          {daySlug},
		"category":      {"social"},
		"price_kes":     {"1500"},
		"capacity":      {"20"},
		"starts_at":     {"2026-12-21T14:00"},
		"status":        {"published"},
		"location_name": {"Dunga"},
		"meeting_point": {"Dunga Gate"},
	}
	reqDay := withAdminCtx(httptest.NewRequest("POST", "/admin/events", strings.NewReader(formDay.Encode())), adminUser)
	reqDay.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recDay := httptest.NewRecorder()
	h.CreateEvent(recDay, reqDay)
	if recDay.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating non-trip event, got %d", recDay.Code)
	}
	evDay, err := database.Queries.GetEventBySlug(ctx, daySlug)
	if err != nil || evDay.IsTrip {
		t.Fatalf("expected created event to have IsTrip=false, got %v (err=%v)", evDay.IsTrip, err)
	}
}

func makeMultipartLodgeReq(t *testing.T, method, urlPath string, fields map[string]string, fileField, filename string, fileData []byte, u gen.User) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if fileField != "" && len(fileData) > 0 {
		part, err := w.CreateFormFile(fileField, filename)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(fileData); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	_ = w.Close()

	req := httptest.NewRequest(method, urlPath, &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return withAdminCtx(req, u)
}

func TestAdminLodges_CRUD_Auth_ImageValidation_SlugUniqueness_HideFromPublic(t *testing.T) {
	database := getTestDB(t)
	if database == nil {
		return
	}
	ctx := context.Background()
	engine := getTestWebEngine(t)
	auditSvc := audit.NewService(database.Queries)
	h := admin.NewHandler(database, engine, auditSvc, nil, nil)
	mediaDir := t.TempDir()
	h.SetMediaDir(mediaDir)

	adminUser := createTestAdminUser(ctx, t, database)
	phone := testutil.NextPhone()
	memberUser, err := database.Queries.CreateUser(ctx, gen.CreateUserParams{
		Email: testutil.NextEmail("lodgemem"), PasswordHash: "hash", FullName: "Member",
		Phone: &phone, Role: "member", TermsAcceptedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	// 1. Non-admin is refused with 403
	memberReq := httptest.NewRequest("GET", "/admin/lodges", nil)
	memberReq = memberReq.WithContext(context.WithValue(memberReq.Context(), httpx.UserKey, &httpx.UserContext{
		ID:    memberUser.ID,
		Role:  memberUser.Role,
		Email: memberUser.Email,
	}))
	recMember := httptest.NewRecorder()
	auth.RequireRole("admin")(http.HandlerFunc(h.ListLodges)).ServeHTTP(recMember, memberReq)
	if recMember.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on /admin/lodges, got %d", recMember.Code)
	}

	// 2. Invalid image is refused
	reqBadImg := makeMultipartLodgeReq(t, "POST", "/admin/lodges", map[string]string{
		"name":     "Bad Image Lodge",
		"location": "Kisumu",
		"is_active": "on",
	}, "image", "evil.jpg", []byte("not an image at all"), adminUser)
	recBadImg := httptest.NewRecorder()
	h.CreateLodge(recBadImg, reqBadImg)
	if recBadImg.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid lodge image, got %d", recBadImg.Code)
	}

	// 3. Negative price_from_kes is refused
	reqNegPrice := makeMultipartLodgeReq(t, "POST", "/admin/lodges", map[string]string{
		"name":           "Neg Price Lodge",
		"location":       "Kisumu",
		"price_from_kes": "-50",
		"is_active":      "on",
	}, "", "", nil, adminUser)
	recNegPrice := httptest.NewRecorder()
	h.CreateLodge(recNegPrice, reqNegPrice)
	if recNegPrice.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative price, got %d", recNegPrice.Code)
	}

	// 4. Create valid active lodge with PNG image
	uniqueName := "Rusinga Eco Lodge " + testutil.NextSlug("x")
	pngBytes := makeValidPNGBytes(t)
	reqCreate1 := makeMultipartLodgeReq(t, "POST", "/admin/lodges", map[string]string{
		"name":           uniqueName,
		"location":       "Rusinga Island",
		"description":    "Quiet island retreat",
		"amenities":      "Lake view\nBreakfast",
		"price_from_kes": "6500",
		"sort_order":     "1",
		"is_featured":    "on",
		"is_active":      "on",
	}, "image", "original-name.png", pngBytes, adminUser)
	recCreate1 := httptest.NewRecorder()
	h.CreateLodge(recCreate1, reqCreate1)
	if recCreate1.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating lodge, got %d (%s)", recCreate1.Code, recCreate1.Body.String())
	}

	// 5. Create second lodge with same name -> slug must be made unique (-2)
	inactiveLoc := "Mbita-" + testutil.NextSlug("loc")
	reqCreate2 := makeMultipartLodgeReq(t, "POST", "/admin/lodges", map[string]string{
		"name":      uniqueName,
		"location":  inactiveLoc,
		"is_active": "false",
	}, "", "", nil, adminUser)
	recCreate2 := httptest.NewRecorder()
	h.CreateLodge(recCreate2, reqCreate2)
	if recCreate2.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating duplicate-named lodge, got %d", recCreate2.Code)
	}

	allLodges, err := database.Queries.ListLodgesAdmin(ctx)
	if err != nil {
		t.Fatalf("list lodges admin: %v", err)
	}
	var lodge1, lodge2 gen.Lodge
	for _, l := range allLodges {
		if l.Name == uniqueName {
			if l.Location == "Rusinga Island" {
				lodge1 = l
			} else if l.Location == inactiveLoc {
				lodge2 = l
			}
		}
	}
	if lodge1.ID == [16]byte{} || lodge2.ID == [16]byte{} {
		t.Fatalf("expected both created lodges in DB")
	}
	if lodge1.Slug == lodge2.Slug {
		t.Fatalf("expected unique slugs for duplicate lodge names, both got %q", lodge1.Slug)
	}
	if lodge1.ImageKey == nil || !strings.HasPrefix(*lodge1.ImageKey, "lodges/") || strings.Contains(*lodge1.ImageKey, "original-name") {
		t.Errorf("expected random filename under lodges/, got %v", lodge1.ImageKey)
	} else {
		if _, err := os.Stat(filepath.Join(mediaDir, filepath.FromSlash(*lodge1.ImageKey))); err != nil {
			t.Errorf("expected saved lodge image on disk: %v", err)
		}
	}

	// 6. Active lodge appears on /trips-and-lodges, inactive lodge2 never appears publicly
	evHandler := events.NewHandler(database.Queries, engine)
	recPub1 := httptest.NewRecorder()
	evHandler.TripsAndLodges(recPub1, httptest.NewRequest("GET", "/trips-and-lodges", nil))
	if !strings.Contains(recPub1.Body.String(), uniqueName) {
		t.Errorf("expected active lodge1 (%q) on public /trips-and-lodges", uniqueName)
	}
	if strings.Contains(recPub1.Body.String(), inactiveLoc) {
		t.Errorf("inactive lodge2 (%q) must NEVER appear on public /trips-and-lodges", inactiveLoc)
	}

	// 7. Toggle lodge1 to hidden -> disappears from public page
	reqToggle := withAdminCtx(httptest.NewRequest("POST", "/admin/lodges/"+lodge1.ID.String()+"/toggle", nil), adminUser)
	recToggle := httptest.NewRecorder()
	h.ToggleLodgeActive(recToggle, reqToggle)
	if recToggle.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 toggling lodge, got %d", recToggle.Code)
	}

	recPub2 := httptest.NewRecorder()
	evHandler.TripsAndLodges(recPub2, httptest.NewRequest("GET", "/trips-and-lodges", nil))
	if strings.Contains(recPub2.Body.String(), uniqueName) {
		t.Errorf("hidden lodge1 (%q) must NOT appear on public /trips-and-lodges", uniqueName)
	}

	// 8. Edit lodge1 keeps existing image when no new file is uploaded
	reqEdit := makeMultipartLodgeReq(t, "POST", "/admin/lodges/"+lodge1.ID.String(), map[string]string{
		"name":           uniqueName,
		"slug":           lodge1.Slug,
		"location":       "Rusinga Island Updated",
		"price_from_kes": "7200",
		"is_active":      "on",
	}, "", "", nil, adminUser)
	recEdit := httptest.NewRecorder()
	h.UpdateLodge(recEdit, reqEdit)
	if recEdit.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 updating lodge, got %d (%s)", recEdit.Code, recEdit.Body.String())
	}
	gotUpdated, err := database.Queries.GetLodgeByID(ctx, lodge1.ID)
	if err != nil {
		t.Fatalf("get updated lodge: %v", err)
	}
	if gotUpdated.Location != "Rusinga Island Updated" || gotUpdated.ImageKey == nil || *gotUpdated.ImageKey != *lodge1.ImageKey {
		t.Errorf("expected updated location and preserved ImageKey, got loc=%q img=%v", gotUpdated.Location, gotUpdated.ImageKey)
	}

	// 9. Admin list page renders with Lodges tab
	recAdminList := httptest.NewRecorder()
	h.ListLodges(recAdminList, withAdminCtx(httptest.NewRequest("GET", "/admin/lodges", nil), adminUser))
	if recAdminList.Code != http.StatusOK || !strings.Contains(recAdminList.Body.String(), `href="/admin/lodges"`) {
		t.Errorf("expected admin lodges list page to render with Lodges tab")
	}
	_ = web.PageData{}
}
