package tickets

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// TicketPNGData holds all fields needed to render a single slot ticket as a PNG.
type TicketPNGData struct {
	Reference     string
	SeatNo        int
	TotalSeats    int
	EventTitle    string
	StartsAt      time.Time
	EndsAt        *time.Time
	Venue         string
	MeetingPoint  string
	HolderName    string
	UnitPriceKes  int32
	TotalKes      int32
	PaidKes       int32
	StatusLabel   string
	QROverlay     string
	QRCodeContent string
	PurchasedAt   time.Time
	SupportPhone  string
	LogoPath      string
}

var (
	colBackdrop  = color.RGBA{R: 236, G: 231, B: 218, A: 255} // #ECE7DA
	colPaper     = color.RGBA{R: 250, G: 246, B: 236, A: 255} // #FAF6EC
	colBorder    = color.RGBA{R: 214, G: 207, B: 190, A: 255} // #D6CFBE
	colInk       = color.RGBA{R: 27, G: 36, B: 32, A: 255}    // #1B2420
	colMuted     = color.RGBA{R: 112, G: 108, B: 98, A: 255}  // #706C62
	colRed       = color.RGBA{R: 185, G: 28, B: 28, A: 255}   // #B91C1C
	colDash      = color.RGBA{R: 168, G: 162, B: 150, A: 255} // #A8A296
	colWhite     = color.RGBA{R: 255, G: 255, B: 255, A: 255}
)

type fontSet struct {
	small      font.Face
	smallBold  font.Face
	body       font.Face
	bodyBold   font.Face
	titleBold  font.Face
	ticketBold font.Face
}

func loadFontSet() (*fontSet, error) {
	reg, err := opentype.Parse(gomono.TTF)
	if err != nil {
		return nil, fmt.Errorf("parse gomono: %w", err)
	}
	bold, err := opentype.Parse(gomonobold.TTF)
	if err != nil {
		return nil, fmt.Errorf("parse gomonobold: %w", err)
	}
	newFace := func(f *opentype.Font, size float64) (font.Face, error) {
		return opentype.NewFace(f, &opentype.FaceOptions{
			Size:    size,
			DPI:     72,
			Hinting: font.HintingFull,
		})
	}
	small, err := newFace(reg, 17)
	if err != nil {
		return nil, err
	}
	smallBold, err := newFace(bold, 17)
	if err != nil {
		return nil, err
	}
	body, err := newFace(reg, 20)
	if err != nil {
		return nil, err
	}
	bodyBold, err := newFace(bold, 20)
	if err != nil {
		return nil, err
	}
	titleBold, err := newFace(bold, 26)
	if err != nil {
		return nil, err
	}
	ticketBold, err := newFace(bold, 34)
	if err != nil {
		return nil, err
	}
	return &fontSet{
		small:      small,
		smallBold:  smallBold,
		body:       body,
		bodyBold:   bodyBold,
		titleBold:  titleBold,
		ticketBold: ticketBold,
	}, nil
}

func (fs *fontSet) close() {
	for _, f := range []font.Face{fs.small, fs.smallBold, fs.body, fs.bodyBold, fs.titleBold, fs.ticketBold} {
		if f != nil {
			_ = f.Close()
		}
	}
}

func nairobiLoc() *time.Location {
	loc, err := time.LoadLocation("Africa/Nairobi")
	if err != nil {
		return time.FixedZone("EAT", 3*3600)
	}
	return loc
}

func formatKES(n int32) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var out []byte
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
		if len(s) > rem {
			out = append(out, ',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		out = append(out, s[i:i+3]...)
		if i+3 < len(s) {
			out = append(out, ',')
		}
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

func measureWidth(face font.Face, s string) int {
	return font.MeasureString(face, s).Ceil()
}

// wrapText wraps s into lines that fit within maxWidth pixels.
// If a single word exceeds maxWidth, it is broken cleanly, truncating with "..." only as a last resort.
func wrapText(face font.Face, s string, maxWidth int) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return []string{"-"}
	}
	if maxWidth <= 20 {
		return []string{s}
	}
	words := strings.Fields(s)
	var lines []string
	cur := ""
	for _, w := range words {
		if cur == "" {
			if measureWidth(face, w) <= maxWidth {
				cur = w
			} else {
				// Break an overlong token across lines, or truncate with "..." if still huge.
				lines = append(lines, splitOrTruncateWord(face, w, maxWidth)...)
			}
			continue
		}
		cand := cur + " " + w
		if measureWidth(face, cand) <= maxWidth {
			cur = cand
		} else {
			lines = append(lines, cur)
			if measureWidth(face, w) <= maxWidth {
				cur = w
			} else {
				broken := splitOrTruncateWord(face, w, maxWidth)
				if len(broken) > 1 {
					lines = append(lines, broken[:len(broken)-1]...)
					cur = broken[len(broken)-1]
				} else {
					cur = broken[0]
				}
			}
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		return []string{"-"}
	}
	return lines
}

func splitOrTruncateWord(face font.Face, w string, maxWidth int) []string {
	runes := []rune(w)
	var out []string
	for len(runes) > 0 {
		if len(out) >= 2 {
			// Last resort truncation if a single unbroken token spans > 2 lines.
			ell := "..."
			cur := string(runes)
			for len(runes) > 0 && measureWidth(face, string(runes)+ell) > maxWidth {
				runes = runes[:len(runes)-1]
			}
			if len(runes) > 0 {
				cur = string(runes) + ell
			} else {
				cur = ell
			}
			out = append(out, cur)
			break
		}
		cut := len(runes)
		for cut > 1 && measureWidth(face, string(runes[:cut])) > maxWidth {
			cut--
		}
		out = append(out, string(runes[:cut]))
		runes = runes[cut:]
	}
	return out
}

func drawString(dst draw.Image, face font.Face, col color.Color, x, baselineY int, s string) {
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(col),
		Face: face,
		Dot:  fixed.P(x, baselineY),
	}
	d.DrawString(s)
}

func drawCentered(dst draw.Image, face font.Face, col color.Color, centerX, baselineY int, s string) {
	w := measureWidth(face, s)
	drawString(dst, face, col, centerX-w/2, baselineY, s)
}

func drawRightAligned(dst draw.Image, face font.Face, col color.Color, rightX, baselineY int, s string) {
	w := measureWidth(face, s)
	drawString(dst, face, col, rightX-w, baselineY, s)
}

func drawDashedHLine(dst *image.RGBA, x1, x2, y int, col color.Color) {
	for x := x1; x < x2; x += 12 {
		end := x + 6
		if end > x2 {
			end = x2
		}
		for px := x; px < end; px++ {
			dst.Set(px, y, col)
			dst.Set(px, y+1, col)
		}
	}
}

func fillCircle(dst *image.RGBA, cx, cy, r int, col color.Color) {
	r2 := r * r
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= r2 {
				dst.Set(cx+dx, cy+dy, col)
			}
		}
	}
}

func resolveTicketLogoPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	for _, cand := range []string{
		filepath.Join("internal", "web", "static", "media", "logo-ticket.png"),
		filepath.Join("..", "web", "static", "media", "logo-ticket.png"),
		filepath.Join("..", "..", "internal", "web", "static", "media", "logo-ticket.png"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// RenderTicketPNG renders a single ticket card as an 800px-wide PNG matching the web ticket receipt.
func RenderTicketPNG(data TicketPNGData) ([]byte, error) {
	fs, err := loadFontSet()
	if err != nil {
		return nil, err
	}
	defer fs.close()

	qrRaw, err := qrcode.Encode(data.QRCodeContent, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("encode qr: %w", err)
	}
	qrImg, err := png.Decode(bytes.NewReader(qrRaw))
	if err != nil {
		return nil, fmt.Errorf("decode qr: %w", err)
	}

	var logoImg image.Image
	if lp := resolveTicketLogoPath(data.LogoPath); lp != "" {
		if rawLogo, rErr := os.ReadFile(lp); rErr == nil {
			if decoded, _, dErr := image.Decode(bytes.NewReader(rawLogo)); dErr == nil {
				logoImg = decoded
			}
		}
	}

	const (
		imgWidth    = 800
		outerPad    = 36
		cardLeft    = outerPad
		cardRight   = imgWidth - outerPad
		cardWidth   = cardRight - cardLeft
		innerPadX   = 44
		contentL    = cardLeft + innerPadX
		contentR    = cardRight - innerPadX
		contentW    = contentR - contentL
		centerX     = imgWidth / 2
		zigzagH     = 14
		zigzagStep  = 24
		logoSize    = 88
		qrDrawSize  = 264
		lineHBody   = 28
		lineHTitle  = 34
		rowGap      = 10
		asteriskRow = "* * * * * * * * * * * * * * * * * *"
	)

	loc := nairobiLoc()
	dateStr := strings.ToUpper(data.StartsAt.In(loc).Format("Mon 02 Jan 2006"))
	timeStr := data.StartsAt.In(loc).Format("3:04 PM")
	if data.EndsAt != nil {
		timeStr += " - " + data.EndsAt.In(loc).Format("3:04 PM")
	}
	purchasedStr := data.PurchasedAt.In(loc).Format("02 Jan 2006")
	statusStr := strings.TrimSpace(data.StatusLabel)
	if statusStr == "" {
		statusStr = "PAID - VALID"
	}

	titleLines := wrapText(fs.titleBold, strings.ToUpper(data.EventTitle), contentW)

	type kvRow struct {
		label      string
		lines      []string
		isRedValue bool
	}
	// Reserve ~220px for the left label so long values wrap cleanly on the right.
	maxValW := contentW - 210
	detailRows := []kvRow{
		{label: "DATE", lines: wrapText(fs.bodyBold, dateStr, maxValW)},
		{label: "TIME", lines: wrapText(fs.bodyBold, timeStr, maxValW)},
		{label: "VENUE", lines: wrapText(fs.bodyBold, data.Venue, maxValW)},
		{label: "MEETING POINT", lines: wrapText(fs.bodyBold, data.MeetingPoint, maxValW)},
		{label: "HOLDER", lines: wrapText(fs.bodyBold, strings.ToUpper(data.HolderName), maxValW)},
		{label: "SLOT", lines: []string{fmt.Sprintf("%d of %d", data.SeatNo, data.TotalSeats)}},
	}

	amountRows := []kvRow{
		{label: "BOOKING TOTAL", lines: []string{"KSh " + formatKES(data.TotalKes)}},
		{label: "BOOKING PAID", lines: []string{"KSh " + formatKES(data.PaidKes)}},
		{label: "STATUS", lines: wrapText(fs.bodyBold, statusStr, maxValW), isRedValue: true},
	}

	// First pass: calculate total height.
	y := outerPad + zigzagH + 28
	if logoImg != nil {
		y += logoSize + 16
	}
	y += 26 // KISUMU SOCIAL ADVENTURES
	if data.SupportPhone != "" {
		y += 24
	}
	y += 22 // gap before asterisks
	y += 24 // asterisks
	y += 30 // EVENT PASS
	y += 24 // asterisks
	y += 16
	y += len(titleLines) * lineHTitle
	y += 22 // gap + dashed line
	for _, r := range detailRows {
		y += len(r.lines)*lineHBody + rowGap
	}
	y += 22 // dashed line + gap
	y += 28 // ITEM / AMT
	y += 30 // Slot N x1 / KSh ...
	y += 22 // dashed line + gap
	for _, r := range amountRows {
		y += len(r.lines)*lineHBody + rowGap
	}
	y += 18
	tearY := y + 14
	y = tearY + 34
	y += 22 // TICKET NO.
	y += 44 // KSA-XXX-N
	y += 18
	y += qrDrawSize + 24 // QR box
	y += 32              // ADMIT ONE
	y += 20              // dashed line
	y += 24              // Present this ticket at the gate.
	y += 24              // Purchased ... . Thank you
	cardBottom := y + 18
	totalHeight := cardBottom + zigzagH + outerPad

	img := image.NewRGBA(image.Rect(0, 0, imgWidth, totalHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(colBackdrop), image.Point{}, draw.Src)

	// Draw cream paper body + border.
	paperRect := image.Rect(cardLeft, outerPad+zigzagH, cardRight, cardBottom)
	draw.Draw(img, paperRect, image.NewUniform(colPaper), image.Point{}, draw.Src)
	for py := paperRect.Min.Y; py < paperRect.Max.Y; py++ {
		img.Set(cardLeft, py, colBorder)
		img.Set(cardRight-1, py, colBorder)
	}

	// Draw zigzag top and bottom teeth.
	for x := cardLeft; x < cardRight; x += zigzagStep {
		toothW := zigzagStep
		if x+toothW > cardRight {
			toothW = cardRight - x
		}
		half := toothW / 2
		for dy := 0; dy < zigzagH; dy++ {
			inset := (zigzagH - 1 - dy) * half / zigzagH
			for px := x + inset; px < x+toothW-inset; px++ {
				img.Set(px, outerPad+dy, colPaper)
				img.Set(px, cardBottom+zigzagH-1-dy, colPaper)
			}
		}
	}

	// Second pass: render content.
	y = outerPad + zigzagH + 28
	if logoImg != nil {
		logoRect := image.Rect(centerX-logoSize/2, y, centerX+logoSize/2, y+logoSize)
		xdraw.CatmullRom.Scale(img, logoRect, logoImg, logoImg.Bounds(), xdraw.Over, nil)
		y += logoSize + 16
	}

	drawCentered(img, fs.bodyBold, colInk, centerX, y+18, "KISUMU SOCIAL ADVENTURES")
	y += 26
	if data.SupportPhone != "" {
		drawCentered(img, fs.small, colMuted, centerX, y+16, data.SupportPhone)
		y += 24
	}
	y += 22

	drawCentered(img, fs.small, colMuted, centerX, y+14, asteriskRow)
	y += 24
	drawCentered(img, fs.bodyBold, colRed, centerX, y+18, "EVENT PASS")
	y += 24
	drawCentered(img, fs.small, colMuted, centerX, y+14, asteriskRow)
	y += 24

	for _, line := range titleLines {
		drawCentered(img, fs.titleBold, colInk, centerX, y+24, line)
		y += lineHTitle
	}
	y += 10
	drawDashedHLine(img, contentL, contentR, y, colDash)
	y += 22

	for _, row := range detailRows {
		drawString(img, fs.body, colMuted, contentL, y+20, row.label)
		for i, line := range row.lines {
			drawRightAligned(img, fs.bodyBold, colInk, contentR, y+20+i*lineHBody, line)
		}
		y += len(row.lines)*lineHBody + rowGap
	}

	y += 6
	drawDashedHLine(img, contentL, contentR, y, colDash)
	y += 22

	drawString(img, fs.smallBold, colMuted, contentL, y+16, "ITEM")
	drawRightAligned(img, fs.smallBold, colMuted, contentR, y+16, "AMT")
	y += 28

	drawString(img, fs.body, colInk, contentL, y+18, fmt.Sprintf("Slot %d x1", data.SeatNo))
	drawRightAligned(img, fs.bodyBold, colInk, contentR, y+18, "KSh "+formatKES(data.UnitPriceKes))
	y += 30

	y += 6
	drawDashedHLine(img, contentL, contentR, y, colDash)
	y += 22

	for _, row := range amountRows {
		valCol := colInk
		if row.isRedValue {
			valCol = colRed
		}
		drawString(img, fs.body, colMuted, contentL, y+20, row.label)
		for i, line := range row.lines {
			drawRightAligned(img, fs.bodyBold, valCol, contentR, y+20+i*lineHBody, line)
		}
		y += len(row.lines)*lineHBody + rowGap
	}

	// Tear line with side notches.
	fillCircle(img, cardLeft, tearY, 15, colBackdrop)
	fillCircle(img, cardRight-1, tearY, 15, colBackdrop)
	drawCentered(img, fs.small, colMuted, centerX, tearY+5, asteriskRow)
	y = tearY + 34

	drawCentered(img, fs.small, colMuted, centerX, y+16, "TICKET NO.")
	y += 24
	drawCentered(img, fs.ticketBold, colInk, centerX, y+32, fmt.Sprintf("%s-%d", data.Reference, data.SeatNo))
	y += 48

	// White QR box.
	qrBoxPad := 14
	qrBoxSize := qrDrawSize + qrBoxPad*2
	qrBoxRect := image.Rect(centerX-qrBoxSize/2, y, centerX+qrBoxSize/2, y+qrBoxSize)
	draw.Draw(img, qrBoxRect, image.NewUniform(colWhite), image.Point{}, draw.Src)
	for x := qrBoxRect.Min.X; x < qrBoxRect.Max.X; x++ {
		img.Set(x, qrBoxRect.Min.Y, colBorder)
		img.Set(x, qrBoxRect.Max.Y-1, colBorder)
	}
	for py := qrBoxRect.Min.Y; py < qrBoxRect.Max.Y; py++ {
		img.Set(qrBoxRect.Min.X, py, colBorder)
		img.Set(qrBoxRect.Max.X-1, py, colBorder)
	}
	qrTargetRect := image.Rect(qrBoxRect.Min.X+qrBoxPad, qrBoxRect.Min.Y+qrBoxPad, qrBoxRect.Max.X-qrBoxPad, qrBoxRect.Max.Y-qrBoxPad)
	xdraw.NearestNeighbor.Scale(img, qrTargetRect, qrImg, qrImg.Bounds(), xdraw.Over, nil)
	if overlay := strings.TrimSpace(data.QROverlay); overlay != "" {
		// Grey out the QR and stamp the overlay label (USED / EXPIRED / VOID) across its center.
		wash := color.NRGBA{R: 235, G: 235, B: 235, A: 190}
		draw.Draw(img, qrTargetRect, image.NewUniform(wash), image.Point{}, draw.Over)
		bandH := 38
		midY := (qrTargetRect.Min.Y + qrTargetRect.Max.Y) / 2
		bandRect := image.Rect(qrTargetRect.Min.X+8, midY-bandH/2, qrTargetRect.Max.X-8, midY+bandH/2)
		draw.Draw(img, bandRect, image.NewUniform(color.NRGBA{R: 255, G: 255, B: 255, A: 240}), image.Point{}, draw.Over)
		drawCentered(img, fs.titleBold, colMuted, centerX, midY+7, strings.ToUpper(overlay))
	}
	y += qrBoxSize + 24

	drawCentered(img, fs.bodyBold, colRed, centerX, y+18, "ADMIT ONE")
	y += 30
	drawDashedHLine(img, contentL, contentR, y, colDash)
	y += 20

	drawCentered(img, fs.small, colMuted, centerX, y+16, "Present this ticket at the gate.")
	y += 24
	drawCentered(img, fs.small, colMuted, centerX, y+16, fmt.Sprintf("Purchased %s . Thank you", purchasedStr))

	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, fmt.Errorf("encode ticket png: %w", err)
	}
	return out.Bytes(), nil
}
