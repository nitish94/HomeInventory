package main

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"hash/crc32"
	"homeinventory/db"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func setupTestEnv(t *testing.T) func() {
	t.Helper()
	tmpFile, err := os.CreateTemp("", "homeinventory_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()

	d, err := db.InitDB(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		d.Close()
		os.Remove(tmpPath)
		t.Fatal(err)
	}

	prevUploadDir := uploadDir
	uploadDir = t.TempDir()
	database = d
	tmpl = initTemplates()

	return func() {
		uploadDir = prevUploadDir
		d.Close()
		os.Remove(tmpPath)
	}
}

func TestHandlersAndCRUD(t *testing.T) {
	cleanup := setupTestEnv(t)
	defer cleanup()

	// Add two locations via POST
	for _, locName := range []string{"Kitchen", "Pantry"} {
		form := url.Values{"name": {locName}}
		req := httptest.NewRequest(http.MethodPost, "/add-location", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		addLocationHandler(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /add-location (%s) status = %d, want 303", locName, rec.Code)
		}
	}

	// Duplicate location returns friendly 409 form error instead of 500
	dupForm := url.Values{"name": {"kitchen"}}
	req := httptest.NewRequest(http.MethodPost, "/add-location", strings.NewReader(dupForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	addLocationHandler(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("duplicate location status = %d, want 409 with friendly message", rec.Code)
	}

	// Rename location to existing name returns friendly 409 form error
	dupRename := url.Values{"name": {"Kitchen"}}
	req = httptest.NewRequest(http.MethodPost, "/edit-location/2", strings.NewReader(dupRename.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	editLocationHandler(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("duplicate rename status = %d, want 409 with friendly message", rec.Code)
	}

	// Add item via POST and merge case-insensitively
	for _, itemName := range []string{"Apples", "apples"} {
		itemForm := url.Values{"name": {itemName}, "count": {"2"}}
		req := httptest.NewRequest(http.MethodPost, "/add-item/1", strings.NewReader(itemForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		addItemHandler(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /add-item/1 status = %d, want 303", rec.Code)
		}
	}

	item, err := database.GetItem(1)
	if err != nil || item.Count != 4 {
		t.Fatalf("expected merged item count 4, got %+v (err=%v)", item, err)
	}

	// Invalid zero count rejected
	badForm := url.Values{"name": {"Oranges"}, "count": {"0"}}
	req = httptest.NewRequest(http.MethodPost, "/add-item/1", strings.NewReader(badForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	addItemHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /add-item/1 invalid count status = %d, want 400", rec.Code)
	}

	// GET on state-changing routes must return 405
	for _, tc := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/increase-item/1", increaseItemHandler},
		{"/decrease-item/1", decreaseItemHandler},
		{"/delete-item/1", deleteItemHandler},
		{"/restore-item/1", restoreItemHandler},
		{"/delete-location/1", deleteLocationHandler},
	} {
		rec = httptest.NewRecorder()
		tc.handler(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s status = %d, want 405", tc.path, rec.Code)
		}
	}

	// POST increase preserves relative redirect and rejects external redirect
	incForm := url.Values{"redirect": {"/?search=App"}}
	req = httptest.NewRequest(http.MethodPost, "/increase-item/1", strings.NewReader(incForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	increaseItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?search=App" {
		t.Fatalf("increase redirect = %d %q, want 303 /?search=App", rec.Code, rec.Header().Get("Location"))
	}

	decForm := url.Values{"redirect": {"//evil.example"}}
	req = httptest.NewRequest(http.MethodPost, "/decrease-item/1", strings.NewReader(decForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	decreaseItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("decrease unsafe redirect = %d %q, want 303 /", rec.Code, rec.Header().Get("Location"))
	}

	// Index and search render 200 cleanly
	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "topbar") || !strings.Contains(rec.Body.String(), "stepper") || !strings.Contains(rec.Body.String(), "theme-toggle") || !strings.Contains(rec.Body.String(), `data-theme="dark"`) {
		t.Fatalf("GET / failed: code=%d", rec.Code)
	}

	// Add/Edit pages render 200 cleanly
	for _, tc := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/add-location", addLocationHandler},
		{"/edit-location/1", editLocationHandler},
		{"/add-item/1", addItemHandler},
	} {
		rec = httptest.NewRecorder()
		tc.handler(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "form-card") {
			t.Fatalf("GET %s failed: code=%d", tc.path, rec.Code)
		}
	}

	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/?search=App", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Apples") {
		t.Fatalf("GET /?search=App failed: code=%d", rec.Code)
	}

	// Edit item page renders location selector & moves item to Pantry (id=2)
	rec = httptest.NewRecorder()
	editItemHandler(rec, httptest.NewRequest(http.MethodGet, "/edit-item/1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Pantry") {
		t.Fatalf("GET /edit-item/1 failed: code=%d", rec.Code)
	}

	moveForm := url.Values{
		"name":        {"Green Apples"},
		"count":       {"6"},
		"unit":        {"kg"},
		"min_count":   {"10"},
		"category":    {"Groceries"},
		"notes":       {"Organic"},
		"location_id": {"2"},
	}
	req = httptest.NewRequest(http.MethodPost, "/edit-item/1", strings.NewReader(moveForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	editItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /edit-item/1 status = %d", rec.Code)
	}
	moved, err := database.GetItem(1)
	if err != nil || moved.LocationID != 2 || moved.Name != "Green Apples" || moved.Count != 6 || moved.Unit != "kg" || moved.MinCount != 10 || moved.Category != "Groceries" || moved.Notes != "Organic" {
		t.Fatalf("expected moved item with details in Pantry(2), got %+v (err=%v)", moved, err)
	}
	if !moved.IsLowStock() {
		t.Fatalf("expected IsLowStock() to be true when count(6) <= min_count(10)")
	}

	// Verify low-stock badge, unit, category, notes render on index and search by category/notes works
	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Low stock") || !strings.Contains(body, "6 kg") || !strings.Contains(body, "Groceries") || !strings.Contains(body, "Organic") {
		t.Fatalf("expected optional item metadata and Low stock badge on index")
	}

	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/?search=Groceries", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Green Apples") {
		t.Fatalf("expected search by category 'Groceries' to return Green Apples")
	}

	// Adding same item name with a different unit does not merge into kg entry
	boxForm := url.Values{"name": {"Green Apples"}, "count": {"2"}, "unit": {"box"}}
	req = httptest.NewRequest(http.MethodPost, "/add-item/2", strings.NewReader(boxForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	addItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /add-item/2 (different unit) status = %d", rec.Code)
	}
	pantryItems, err := database.GetItems(2)
	if err != nil || len(pantryItems) != 2 {
		t.Fatalf("expected 2 separate items for different units, got %+v (err=%v)", pantryItems, err)
	}

	// Low-stock filter returns only items at or below min_count (Green Apples 6 kg, not 2 box)
	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/?low_stock=1", nil))
	lowBody := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(lowBody, "Low Stock Items") || !strings.Contains(lowBody, "6 kg") || strings.Contains(lowBody, "2 box") {
		t.Fatalf("GET /?low_stock=1 failed: code=%d", rec.Code)
	}

	// Export CSV succeeds and contains header + item rows
	rec = httptest.NewRecorder()
	exportCSVHandler(rec, httptest.NewRequest(http.MethodGet, "/export.csv", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("GET /export.csv failed: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	csvRows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil || len(csvRows) != 3 || csvRows[0][0] != "location_id" {
		t.Fatalf("unexpected CSV export rows: %v (err=%v)", csvRows, err)
	}

	// Export TOML succeeds with clean fields
	rec = httptest.NewRecorder()
	exportHandler(rec, httptest.NewRequest(http.MethodGet, "/export.toml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /export.toml status = %d, body = %s", rec.Code, rec.Body.String())
	}
	bodyTOML := rec.Body.String()
	if strings.Contains(bodyTOML, "Valid =") {
		t.Fatalf("expected clean TOML without sql.NullString struct fields, got:\n%s", bodyTOML)
	}
	var parsed map[string]any
	if _, err := toml.Decode(bodyTOML, &parsed); err != nil {
		t.Fatalf("exported TOML failed to parse: %v\n%s", err, bodyTOML)
	}

	// Delete both items in Pantry then re-add item with same name -> new active row must appear
	for _, idPath := range []string{"/delete-item/1", "/delete-item/2"} {
		rec = httptest.NewRecorder()
		deleteItemHandler(rec, httptest.NewRequest(http.MethodPost, idPath, nil))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST %s status = %d", idPath, rec.Code)
		}
	}

	readdForm := url.Values{"name": {"Green Apples"}, "count": {"3"}}
	req = httptest.NewRequest(http.MethodPost, "/add-item/2", strings.NewReader(readdForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	addItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("re-add status = %d, want 303", rec.Code)
	}

	activeItems, err := database.GetItems(2)
	if err != nil || len(activeItems) != 1 || activeItems[0].Count != 3 {
		t.Fatalf("expected 1 active Green Apples(3) in Pantry, got: %+v (err=%v)", activeItems, err)
	}

	// Location history renders both item statuses (with Restore button) and activity log entries
	rec = httptest.NewRecorder()
	locationHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/location-history/2", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Activity Log") || !strings.Contains(rec.Body.String(), "remove") || !strings.Contains(rec.Body.String(), "/restore-item/") {
		t.Fatalf("GET /location-history/2 missing activity log or restore button: code=%d", rec.Code)
	}

	// Restore deleted item (id=2, 2 box) via POST
	restoreForm := url.Values{"redirect": {"/location-history/2"}}
	req = httptest.NewRequest(http.MethodPost, "/restore-item/2", strings.NewReader(restoreForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	restoreItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/location-history/2" {
		t.Fatalf("POST /restore-item/2 status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	activeAfterRestore, err := database.GetItems(2)
	if err != nil || len(activeAfterRestore) != 2 {
		t.Fatalf("expected 2 active items after restore, got %+v (err=%v)", activeAfterRestore, err)
	}
	historyEntries, err := database.GetLocationHistory(2)
	if err != nil || len(historyEntries) == 0 || historyEntries[0].Action != "restore" {
		t.Fatalf("expected latest history action 'restore', got %+v (err=%v)", historyEntries, err)
	}

	// Delete location cascades cleanly even when items and item_history exist
	rec = httptest.NewRecorder()
	deleteLocationHandler(rec, httptest.NewRequest(http.MethodPost, "/delete-location/2", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /delete-location/2 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	locs, err := database.GetLocations()
	if err != nil || len(locs) != 1 || locs[0].Name != "Kitchen" {
		t.Fatalf("expected only Kitchen remaining, got %+v (err=%v)", locs, err)
	}
}

func TestItemImageUploadCompressionAndCleanup(t *testing.T) {
	cleanup := setupTestEnv(t)
	defer cleanup()

	if err := database.AddLocation("Garage"); err != nil {
		t.Fatal(err)
	}

	// Build a 1000x800 PNG to verify server-side resize (max 480px) & JPEG compression
	srcImg := image.NewRGBA(image.Rect(0, 0, 1000, 800))
	for y := 0; y < 800; y++ {
		for x := 0; x < 1000; x++ {
			srcImg.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 180, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, srcImg); err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("name", "Drill")
	mw.WriteField("count", "1")
	mw.WriteField("unit", "pcs")
	fw, err := mw.CreateFormFile("image", "drill.png")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(pngBuf.Bytes())
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/add-item/1", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	addItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("multipart add-item status = %d, body = %s", rec.Code, rec.Body.String())
	}

	items, err := database.GetItems(1)
	if err != nil || len(items) != 1 || items[0].ImagePath == "" {
		t.Fatalf("expected item with ImagePath, got %+v (err=%v)", items, err)
	}
	imgName := items[0].ImagePath
	if !strings.HasSuffix(imgName, ".jpg") {
		t.Fatalf("expected .jpg filename, got %q", imgName)
	}

	savedBytes, err := os.ReadFile(filepath.Join(uploadDir, imgName))
	if err != nil {
		t.Fatalf("saved image missing: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(savedBytes))
	if err != nil {
		t.Fatalf("saved image not valid JPEG: %v", err)
	}
	if decoded.Bounds().Dx() != 480 || decoded.Bounds().Dy() != 384 {
		t.Fatalf("expected resized 480x384 JPEG, got %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}

	// Serve uploaded thumbnail safely
	rec = httptest.NewRecorder()
	uploadsHandler(rec, httptest.NewRequest(http.MethodGet, "/uploads/"+imgName, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("GET /uploads/%s failed: code=%d ct=%q", imgName, rec.Code, rec.Header().Get("Content-Type"))
	}

	// Reject path traversal
	rec = httptest.NewRecorder()
	uploadsHandler(rec, httptest.NewRequest(http.MethodGet, "/uploads/../secret.jpg", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for traversal path, got %d", rec.Code)
	}

	// Reject invalid image payload
	var badBody bytes.Buffer
	badMW := multipart.NewWriter(&badBody)
	badMW.WriteField("name", "Bad")
	badMW.WriteField("count", "1")
	badFW, _ := badMW.CreateFormFile("image", "bad.jpg")
	badFW.Write([]byte("not an image"))
	badMW.Close()
	req = httptest.NewRequest(http.MethodPost, "/add-item/1", &badBody)
	req.Header.Set("Content-Type", badMW.FormDataContentType())
	rec = httptest.NewRecorder()
	addItemHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid image upload, got %d", rec.Code)
	}

	// Reject abnormal pixel dimensions (decompression bomb) before allocating full image
	ihdr := []byte{
		'I', 'H', 'D', 'R',
		0x00, 0x00, 0x75, 0x30, // width = 30000
		0x00, 0x00, 0x75, 0x30, // height = 30000
		0x08, 0x02, 0x00, 0x00, 0x00,
	}
	var abnormalPNG bytes.Buffer
	abnormalPNG.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	binary.Write(&abnormalPNG, binary.BigEndian, uint32(13))
	abnormalPNG.Write(ihdr)
	binary.Write(&abnormalPNG, binary.BigEndian, crc32.ChecksumIEEE(ihdr))
	if _, err := processAndSaveImage(bytes.NewReader(abnormalPNG.Bytes())); err == nil || !strings.Contains(err.Error(), "abnormal") {
		t.Fatalf("expected abnormal image dimensions error, got: %v", err)
	}

	// Index renders thumbnail button and lightbox dialog
	rec = httptest.NewRecorder()
	indexHandler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), "/uploads/"+imgName) || !strings.Contains(rec.Body.String(), "photo-lightbox") {
		t.Fatalf("expected index to render thumbnail and lightbox")
	}

	// Removing picture via edit-item deletes the stored file
	rmForm := url.Values{"name": {"Drill"}, "count": {"1"}, "remove_image": {"1"}}
	req = httptest.NewRequest(http.MethodPost, "/edit-item/1", strings.NewReader(rmForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	editItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("edit-item remove_image status = %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(uploadDir, imgName)); !os.IsNotExist(err) {
		t.Fatalf("expected old image file %q to be deleted after remove_image", imgName)
	}
}

func TestExistingInventoryDBCompatible(t *testing.T) {
	raw, err := os.ReadFile("inventory.db")
	if os.IsNotExist(err) {
		t.Skip("inventory.db not present")
	}
	if err != nil {
		t.Fatalf("ReadFile(inventory.db): %v", err)
	}
	tmpFile, err := os.CreateTemp("", "existing_inv_copy_*.db")
	if err != nil {
		t.Fatal(err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpPath)

	d, err := db.InitDB(tmpPath)
	if err != nil {
		t.Fatalf("InitDB(copy): %v", err)
	}
	defer d.Close()

	if err := d.Migrate(); err != nil {
		t.Fatalf("Migrate(inventory.db copy): %v", err)
	}

	locs, err := d.GetAllLocationsWithItems()
	if err != nil {
		t.Fatalf("GetAllLocationsWithItems(inventory.db): %v", err)
	}
	for _, l := range locs {
		if _, err := d.GetLocationHistory(l.Location.ID); err != nil {
			t.Fatalf("GetLocationHistory(%d): %v", l.Location.ID, err)
		}
	}
}
