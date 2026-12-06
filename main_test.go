package main

import (
	"homeinventory/db"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

	database = d
	tmpl = initTemplates()

	return func() {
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
	req := httptest.NewRequest(http.MethodPost, "/add-item/1", strings.NewReader(badForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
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

	moveForm := url.Values{"name": {"Green Apples"}, "count": {"6"}, "location_id": {"2"}}
	req = httptest.NewRequest(http.MethodPost, "/edit-item/1", strings.NewReader(moveForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	editItemHandler(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /edit-item/1 status = %d", rec.Code)
	}
	moved, err := database.GetItem(1)
	if err != nil || moved.LocationID != 2 || moved.Name != "Green Apples" || moved.Count != 6 {
		t.Fatalf("expected moved item in Pantry(2), got %+v (err=%v)", moved, err)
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

	// Delete item then re-add item with same name -> new active row must appear
	rec = httptest.NewRecorder()
	deleteItemHandler(rec, httptest.NewRequest(http.MethodPost, "/delete-item/1", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /delete-item/1 status = %d", rec.Code)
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

	// Location history renders both item statuses and activity log entries
	rec = httptest.NewRecorder()
	locationHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/location-history/2", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Activity Log") || !strings.Contains(rec.Body.String(), "remove") {
		t.Fatalf("GET /location-history/2 missing activity log: code=%d", rec.Code)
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

func TestExistingInventoryDBCompatible(t *testing.T) {
	if _, err := os.Stat("inventory.db"); os.IsNotExist(err) {
		t.Skip("inventory.db not present")
	}
	d, err := db.InitDB("inventory.db")
	if err != nil {
		t.Fatalf("InitDB(inventory.db): %v", err)
	}
	defer d.Close()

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
