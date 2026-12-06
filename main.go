package main

import (
	"bytes"
	"embed"
	"flag"
	"homeinventory/db"
	"html/template"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

//go:embed templates/*.html
var templateFS embed.FS

var database *db.DB
var tmpl *template.Template

func initTemplates() *template.Template {
	return template.Must(template.ParseFS(templateFS, "templates/*.html"))
}

// PageData holds view state passed to index.html for both browsing and search results.
type PageData struct {
	LocationsWithItems []db.LocationWithItems
	SearchResults      []db.ItemWithLocation
	SearchQuery        string
	IsSearch           bool
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()

	dbExists := true
	if _, err := os.Stat("inventory.db"); os.IsNotExist(err) {
		file, err := os.Create("inventory.db")
		if err != nil {
			log.Fatal(err)
		}
		file.Close()
		dbExists = false
	}

	var err error
	database, err = db.InitDB("inventory.db")
	if err != nil {
		log.Fatal(err)
	}
	defer database.Close()

	if err := database.Migrate(); err != nil {
		log.Fatal(err)
	}

	// Insert mock data only if database was just created
	if !dbExists {
		err = database.AddLocation("Kitchen")
		if err != nil {
			log.Fatal(err)
		}
		err = database.AddItem("Apples", 5, 1)
		if err != nil {
			log.Fatal(err)
		}
		log.Println("Mock data inserted: Kitchen with 5 Apples")
	}

	tmpl = initTemplates()

	http.HandleFunc("/", indexHandler)
	http.HandleFunc("/add-location", addLocationHandler)
	http.HandleFunc("/edit-location/", editLocationHandler)
	http.HandleFunc("/delete-location/", deleteLocationHandler)
	http.HandleFunc("/add-item/", addItemHandler)
	http.HandleFunc("/edit-item/", editItemHandler)
	http.HandleFunc("/delete-item/", deleteItemHandler)
	http.HandleFunc("/increase-item/", increaseItemHandler)
	http.HandleFunc("/decrease-item/", decreaseItemHandler)
	http.HandleFunc("/location-history/", locationHistoryHandler)
	http.HandleFunc("/export.toml", exportHandler)

	log.Printf("Server starting on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// renderTemplate executes name into a buffer first so template errors return HTTP 500 cleanly.
func renderTemplate(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

// parseIDFromPath extracts a positive integer ID following prefix in the request URL path.
func parseIDFromPath(r *http.Request, prefix string) (int, bool) {
	idStr := strings.TrimPrefix(r.URL.Path, prefix)
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// redirectTarget returns a safe relative redirect path from the request form, defaulting to "/".
func redirectTarget(r *http.Request) string {
	target := r.FormValue("redirect")
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
		return target
	}
	return "/"
}

func indexHandler(w http.ResponseWriter, r *http.Request) {
	searchQuery := r.URL.Query().Get("search")
	var data PageData
	if searchQuery != "" {
		results, err := database.SearchItems(searchQuery)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data = PageData{
			SearchResults: results,
			SearchQuery:   searchQuery,
			IsSearch:      true,
		}
	} else {
		locationsWithItems, err := database.GetAllLocationsWithItems()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data = PageData{
			LocationsWithItems: locationsWithItems,
			IsSearch:           false,
		}
	}
	renderTemplate(w, "index.html", data)
}

func addLocationHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		renderTemplate(w, "add_location.html", nil)
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			http.Error(w, "Name required", http.StatusBadRequest)
			return
		}
		err := database.AddLocation(name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	} else {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func editLocationHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDFromPath(r, "/edit-location/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		loc, err := database.GetLocation(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		renderTemplate(w, "edit_location.html", loc)
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			http.Error(w, "Name required", http.StatusBadRequest)
			return
		}
		err := database.RenameLocation(id, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	} else {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func deleteLocationHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, ok := parseIDFromPath(r, "/delete-location/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := database.DeleteLocation(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, redirectTarget(r), http.StatusSeeOther)
}

func addItemHandler(w http.ResponseWriter, r *http.Request) {
	locID, ok := parseIDFromPath(r, "/add-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		loc, err := database.GetLocation(locID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		data := struct {
			LocationID   int
			LocationName string
		}{
			LocationID:   loc.ID,
			LocationName: loc.Name,
		}
		renderTemplate(w, "add_item.html", data)
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		countStr := r.FormValue("count")
		count, err := strconv.Atoi(countStr)
		if err != nil || name == "" || count < 1 {
			http.Error(w, "Invalid input", http.StatusBadRequest)
			return
		}
		err = database.AddItem(name, count, locID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	} else {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func editItemHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDFromPath(r, "/edit-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		item, err := database.GetItem(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		locations, err := database.GetLocations()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data := struct {
			ID         int
			Name       string
			Count      int
			LocationID int
			Locations  []db.Location
		}{
			ID:         item.ID,
			Name:       item.Name,
			Count:      item.Count,
			LocationID: item.LocationID,
			Locations:  locations,
		}
		renderTemplate(w, "edit_item.html", data)
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		countStr := r.FormValue("count")
		count, err := strconv.Atoi(countStr)
		if err != nil || name == "" || count < 0 {
			http.Error(w, "Invalid input", http.StatusBadRequest)
			return
		}
		locationID := 0
		if locStr := strings.TrimSpace(r.FormValue("location_id")); locStr != "" {
			parsedLocID, err := strconv.Atoi(locStr)
			if err != nil || parsedLocID <= 0 {
				http.Error(w, "Invalid location", http.StatusBadRequest)
				return
			}
			locationID = parsedLocID
		}
		err = database.UpdateItem(id, name, count, locationID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	} else {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func deleteItemHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, ok := parseIDFromPath(r, "/delete-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := database.DeleteItem(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, redirectTarget(r), http.StatusSeeOther)
}

func increaseItemHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, ok := parseIDFromPath(r, "/increase-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := database.IncreaseItemCount(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, redirectTarget(r), http.StatusSeeOther)
}

func decreaseItemHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, ok := parseIDFromPath(r, "/decrease-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := database.DecreaseItemCount(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, redirectTarget(r), http.StatusSeeOther)
}

func locationHistoryHandler(w http.ResponseWriter, r *http.Request) {
	locID, ok := parseIDFromPath(r, "/location-history/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	loc, err := database.GetLocation(locID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	items, err := database.GetAllItemsForLocation(locID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	history, err := database.GetLocationHistory(locID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data := struct {
		Location *db.Location
		Items    []db.Item
		History  []db.ItemHistory
	}{
		Location: loc,
		Items:    items,
		History:  history,
	}
	renderTemplate(w, "location_history.html", data)
}

type exportItem struct {
	ID        int    `toml:"id"`
	Name      string `toml:"name"`
	Count     int    `toml:"count"`
	CreatedAt string `toml:"created_at,omitempty"`
}

type exportLocation struct {
	ID    int          `toml:"id"`
	Name  string       `toml:"name"`
	Items []exportItem `toml:"items"`
}

func exportHandler(w http.ResponseWriter, r *http.Request) {
	data, err := database.GetAllLocationsWithItems()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	locations := make([]exportLocation, 0, len(data))
	for _, entry := range data {
		items := make([]exportItem, 0, len(entry.Items))
		for _, item := range entry.Items {
			items = append(items, exportItem{
				ID:        item.ID,
				Name:      item.Name,
				Count:     item.Count,
				CreatedAt: item.CreatedAt.String,
			})
		}
		locations = append(locations, exportLocation{
			ID:    entry.Location.ID,
			Name:  entry.Location.Name,
			Items: items,
		})
	}
	payload := struct {
		Locations []exportLocation `toml:"locations"`
	}{
		Locations: locations,
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(payload); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/toml")
	w.Header().Set("Content-Disposition", "attachment; filename=\"inventory.toml\"")
	w.Write(buf.Bytes())
}
