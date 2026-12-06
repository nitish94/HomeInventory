package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"flag"
	"homeinventory/db"
	"html/template"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed templates/*.html
var templateFS embed.FS

var database *db.DB
var tmpl *template.Template
var uploadDir = "uploads"

const (
	maxUploadBytes  = 50 << 20 // 50 MiB raw upload limit before server-side resize/compression
	maxSourceDim    = 16384    // Guard against abnormal/decompression-bomb pixel dimensions
	maxSourcePixels = 100_000_000
	maxImageDim     = 480
	jpegQuality     = 65
)

func initTemplates() *template.Template {
	return template.Must(template.ParseFS(templateFS, "templates/*.html"))
}

// PageData holds view state passed to index.html for browsing, search, and low-stock views.
type PageData struct {
	LocationsWithItems []db.LocationWithItems
	SearchResults      []db.ItemWithLocation
	SearchQuery        string
	IsSearch           bool
	IsLowStock         bool
	LowStockCount      int
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	openFlag := flag.Bool("open", false, "Open the web UI in the default browser on startup")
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
	http.HandleFunc("/restore-item/", restoreItemHandler)
	http.HandleFunc("/increase-item/", increaseItemHandler)
	http.HandleFunc("/decrease-item/", decreaseItemHandler)
	http.HandleFunc("/location-history/", locationHistoryHandler)
	http.HandleFunc("/export.toml", exportHandler)
	http.HandleFunc("/export.csv", exportCSVHandler)
	http.HandleFunc("/uploads/", uploadsHandler)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}

	url := browserURL(ln.Addr().String())
	log.Printf("Server starting on %s", url)
	if *openFlag {
		go openBrowser(url)
	}

	srv := &http.Server{Handler: nil}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Graceful shutdown error: %v", err)
	}
}

func browserURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("Could not open browser: %v", err)
	}
}

// renderTemplate executes name into a buffer first so template errors return HTTP 500 cleanly.
func renderTemplate(w http.ResponseWriter, name string, data any) {
	renderTemplateWithStatus(w, http.StatusOK, name, data)
}

func renderTemplateWithStatus(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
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
	lowStockCount, err := database.CountLowStockItems()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	searchQuery := strings.TrimSpace(r.URL.Query().Get("search"))
	lowStockOnly := r.URL.Query().Get("low_stock") == "1"

	data := PageData{
		LowStockCount: lowStockCount,
	}
	if lowStockOnly {
		results, err := database.GetLowStockItems()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data.SearchResults = results
		data.IsLowStock = true
	} else if searchQuery != "" {
		results, err := database.SearchItems(searchQuery)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data.SearchResults = results
		data.SearchQuery = searchQuery
		data.IsSearch = true
	} else {
		locationsWithItems, err := database.GetAllLocationsWithItems()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data.LocationsWithItems = locationsWithItems
	}
	renderTemplate(w, "index.html", data)
}

type locationFormData struct {
	ID    int
	Name  string
	Error string
}

func addLocationHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		renderTemplate(w, "add_location.html", locationFormData{})
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			renderTemplateWithStatus(w, http.StatusBadRequest, "add_location.html", locationFormData{
				Error: "Location name is required.",
			})
			return
		}
		err := database.AddLocation(name)
		if errors.Is(err, db.ErrLocationExists) {
			renderTemplateWithStatus(w, http.StatusConflict, "add_location.html", locationFormData{
				Name:  name,
				Error: "A location with that name already exists.",
			})
			return
		}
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
		renderTemplate(w, "edit_location.html", locationFormData{ID: loc.ID, Name: loc.Name})
	} else if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			renderTemplateWithStatus(w, http.StatusBadRequest, "edit_location.html", locationFormData{
				ID:    id,
				Error: "Location name is required.",
			})
			return
		}
		err := database.RenameLocation(id, name)
		if errors.Is(err, db.ErrLocationExists) {
			renderTemplateWithStatus(w, http.StatusConflict, "edit_location.html", locationFormData{
				ID:    id,
				Name:  name,
				Error: "A location with that name already exists.",
			})
			return
		}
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
	imagePaths, _ := database.GetLocationImagePaths(id)
	if err := database.DeleteLocation(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, p := range imagePaths {
		removeUploadedFile(p)
	}
	http.Redirect(w, r, redirectTarget(r), http.StatusSeeOther)
}

func parseRequestForm(r *http.Request) error {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return r.ParseMultipartForm(maxUploadBytes)
	}
	return r.ParseForm()
}

func parseItemDetails(r *http.Request) (db.ItemDetails, bool) {
	minCount := 0
	if raw := strings.TrimSpace(r.FormValue("min_count")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return db.ItemDetails{}, false
		}
		minCount = parsed
	}
	return db.ItemDetails{
		Unit:     strings.TrimSpace(r.FormValue("unit")),
		MinCount: minCount,
		Category: strings.TrimSpace(r.FormValue("category")),
		Notes:    strings.TrimSpace(r.FormValue("notes")),
	}, true
}

func resizeBilinear(src image.Image, dstW, dstH int) image.Image {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*float64(srcH)/float64(dstH) - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*float64(srcW)/float64(dstW) - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			fx := sx - float64(x0)

			c00 := color.NRGBAModel.Convert(src.At(b.Min.X+x0, b.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(b.Min.X+x1, b.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(b.Min.X+x0, b.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(b.Min.X+x1, b.Min.Y+y1)).(color.NRGBA)

			lerp := func(a, b, c, d uint8) uint8 {
				top := float64(a)*(1-fx) + float64(b)*fx
				bot := float64(c)*(1-fx) + float64(d)*fx
				return uint8(top*(1-fy) + bot*fy + 0.5)
			}
			// Composite against white background so transparent PNGs compress cleanly to JPEG.
			alpha := lerp(c00.A, c10.A, c01.A, c11.A)
			blend := func(ch uint8) uint8 {
				a := float64(alpha) / 255.0
				return uint8(float64(ch)*a + 255.0*(1-a) + 0.5)
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: blend(lerp(c00.R, c10.R, c01.R, c11.R)),
				G: blend(lerp(c00.G, c10.G, c01.G, c11.G)),
				B: blend(lerp(c00.B, c10.B, c01.B, c11.B)),
				A: 255,
			})
		}
	}
	return dst
}

// processAndSaveImage validates that the upload is a normal image, scales it down to
// maxImageDim, re-encodes it as a compressed JPEG, and stores it under uploadDir.
func processAndSaveImage(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxUploadBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxUploadBytes {
		return "", errors.New("image too large (max 50 MB)")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("unsupported or invalid image file")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSourceDim || cfg.Height > maxSourceDim || int64(cfg.Width)*int64(cfg.Height) > maxSourcePixels {
		return "", errors.New("abnormal image dimensions")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("unsupported or invalid image file")
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return "", errors.New("invalid image dimensions")
	}
	if w > maxImageDim || h > maxImageDim {
		if w >= h {
			h = h * maxImageDim / w
			if h < 1 {
				h = 1
			}
			w = maxImageDim
		} else {
			w = w * maxImageDim / h
			if w < 1 {
				w = 1
			}
			h = maxImageDim
		}
		img = resizeBilinear(img, w, h)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return "", err
	}

	var randBytes [16]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return "", err
	}
	filename := hex.EncodeToString(randBytes[:]) + ".jpg"

	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(uploadDir, filename), buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return filename, nil
}

func removeUploadedFile(filename string) {
	if filename == "" || filepath.Base(filename) != filename || strings.Contains(filename, "..") {
		return
	}
	_ = os.Remove(filepath.Join(uploadDir, filename))
}

func uploadsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/uploads/")
	if name == "" || filepath.Base(name) != name || strings.Contains(name, "..") || !strings.HasSuffix(name, ".jpg") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeFile(w, r, filepath.Join(uploadDir, name))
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
			Unit         string
			MinCount     int
			Category     string
			Notes        string
			ImagePath    string
		}{
			LocationID:   loc.ID,
			LocationName: loc.Name,
		}
		renderTemplate(w, "add_item.html", data)
	} else if r.Method == http.MethodPost {
		if err := parseRequestForm(r); err != nil {
			http.Error(w, "Invalid form submission", http.StatusBadRequest)
			return
		}
		name := strings.TrimSpace(r.FormValue("name"))
		countStr := r.FormValue("count")
		count, err := strconv.Atoi(countStr)
		details, validDetails := parseItemDetails(r)
		if err != nil || name == "" || count < 1 || !validDetails {
			http.Error(w, "Invalid input", http.StatusBadRequest)
			return
		}
		if file, _, err := r.FormFile("image"); err == nil {
			defer file.Close()
			savedPath, imgErr := processAndSaveImage(file)
			if imgErr != nil {
				http.Error(w, imgErr.Error(), http.StatusBadRequest)
				return
			}
			details.ImagePath = savedPath
		} else if !errors.Is(err, http.ErrMissingFile) && !errors.Is(err, http.ErrNotMultipart) {
			http.Error(w, "Failed to read image upload", http.StatusBadRequest)
			return
		}

		err = database.AddItemWithDetails(name, count, locID, details)
		if err != nil {
			removeUploadedFile(details.ImagePath)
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
			Unit       string
			MinCount   int
			Category   string
			Notes      string
			ImagePath  string
			LocationID int
			Locations  []db.Location
		}{
			ID:         item.ID,
			Name:       item.Name,
			Count:      item.Count,
			Unit:       item.Unit,
			MinCount:   item.MinCount,
			Category:   item.Category,
			Notes:      item.Notes,
			ImagePath:  item.ImagePath,
			LocationID: item.LocationID,
			Locations:  locations,
		}
		renderTemplate(w, "edit_item.html", data)
	} else if r.Method == http.MethodPost {
		if err := parseRequestForm(r); err != nil {
			http.Error(w, "Invalid form submission", http.StatusBadRequest)
			return
		}
		existingItem, err := database.GetItem(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimSpace(r.FormValue("name"))
		countStr := r.FormValue("count")
		count, err := strconv.Atoi(countStr)
		details, validDetails := parseItemDetails(r)
		if err != nil || name == "" || count < 0 || !validDetails {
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

		details.ImagePath = existingItem.ImagePath
		if r.FormValue("remove_image") == "1" {
			details.ImagePath = ""
		}
		var newlyUploaded string
		if file, _, err := r.FormFile("image"); err == nil {
			defer file.Close()
			savedPath, imgErr := processAndSaveImage(file)
			if imgErr != nil {
				http.Error(w, imgErr.Error(), http.StatusBadRequest)
				return
			}
			newlyUploaded = savedPath
			details.ImagePath = savedPath
		} else if !errors.Is(err, http.ErrMissingFile) && !errors.Is(err, http.ErrNotMultipart) {
			http.Error(w, "Failed to read image upload", http.StatusBadRequest)
			return
		}

		err = database.UpdateItem(id, name, count, locationID, details)
		if err != nil {
			removeUploadedFile(newlyUploaded)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if existingItem.ImagePath != "" && existingItem.ImagePath != details.ImagePath {
			removeUploadedFile(existingItem.ImagePath)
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

func restoreItemHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, ok := parseIDFromPath(r, "/restore-item/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := database.RestoreItem(id); err != nil {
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
	Unit      string `toml:"unit,omitempty"`
	MinCount  int    `toml:"min_count,omitempty"`
	Category  string `toml:"category,omitempty"`
	Notes     string `toml:"notes,omitempty"`
	ImagePath string `toml:"image_path,omitempty"`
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
				Unit:      item.Unit,
				MinCount:  item.MinCount,
				Category:  item.Category,
				Notes:     item.Notes,
				ImagePath: item.ImagePath,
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

func exportCSVHandler(w http.ResponseWriter, r *http.Request) {
	data, err := database.GetAllLocationsWithItems()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	if err := cw.Write([]string{"location_id", "location_name", "item_id", "item_name", "count", "unit", "min_count", "category", "notes", "created_at"}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, entry := range data {
		for _, item := range entry.Items {
			row := []string{
				strconv.Itoa(entry.Location.ID),
				entry.Location.Name,
				strconv.Itoa(item.ID),
				item.Name,
				strconv.Itoa(item.Count),
				item.Unit,
				strconv.Itoa(item.MinCount),
				item.Category,
				item.Notes,
				item.CreatedAt.String,
			}
			if err := cw.Write(row); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"inventory.csv\"")
	w.Write(buf.Bytes())
}
