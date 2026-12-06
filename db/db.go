package db

import (
	"database/sql"
	"errors"

	_ "github.com/glebarez/sqlite"
)

// ErrLocationExists is returned when adding or renaming a location to an existing name.
var ErrLocationExists = errors.New("a location with that name already exists")

// DB wraps the SQLite database connection used by the inventory application.
type DB struct {
	*sql.DB
}

// Location represents a storage location (e.g., room or cabinet).
type Location struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Item represents an inventory item belonging to a Location (soft-deleted when DeletedAt is valid).
type Item struct {
	ID         int            `json:"id"`
	Name       string         `json:"name"`
	Count      int            `json:"count"`
	Unit       string         `json:"unit"`
	MinCount   int            `json:"min_count"`
	Category   string         `json:"category"`
	Notes      string         `json:"notes"`
	ImagePath  string         `json:"image_path"`
	LocationID int            `json:"location_id"`
	CreatedAt  sql.NullString `json:"created_at"`
	DeletedAt  sql.NullString `json:"deleted_at"`
}

// ItemDetails holds optional metadata fields for creating or updating an Item.
type ItemDetails struct {
	Unit      string
	MinCount  int
	Category  string
	Notes     string
	ImagePath string
}

// IsLowStock reports whether a low-stock threshold is configured and current count is at or below it.
func (i Item) IsLowStock() bool {
	return i.MinCount > 0 && i.Count <= i.MinCount
}

// InitDB opens the SQLite database at filepath and enables foreign keys, WAL mode, and a busy timeout.
func InitDB(filepath string) (*DB, error) {
	db, err := sql.Open("sqlite", filepath)
	if err != nil {
		return nil, err
	}
	// Keep a single connection so SQLite PRAGMA settings apply consistently and avoid write-lock contention.
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 5000",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &DB{db}, nil
}

// Migrate creates the locations, items, and item_history tables if they do not exist
// and adds any new optional columns missing from existing databases.
func (db *DB) Migrate() error {
	query := `
	CREATE TABLE IF NOT EXISTS locations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE
	);
	CREATE TABLE IF NOT EXISTS items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		count INTEGER NOT NULL DEFAULT 0,
		unit TEXT NOT NULL DEFAULT '',
		min_count INTEGER NOT NULL DEFAULT 0,
		category TEXT NOT NULL DEFAULT '',
		notes TEXT NOT NULL DEFAULT '',
		image_path TEXT NOT NULL DEFAULT '',
		location_id INTEGER NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		deleted_at DATETIME NULL,
		FOREIGN KEY (location_id) REFERENCES locations(id) ON DELETE CASCADE
	);
	CREATE TABLE IF NOT EXISTS item_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		item_id INTEGER,
		action TEXT NOT NULL,
		quantity INTEGER NOT NULL,
		timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (item_id) REFERENCES items(id)
	);`
	if _, err := db.Exec(query); err != nil {
		return err
	}
	return db.ensureItemColumns()
}

func (db *DB) ensureItemColumns() error {
	rows, err := db.Query("PRAGMA table_info(items)")
	if err != nil {
		return err
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	migrations := []struct {
		col string
		ddl string
	}{
		{"unit", "ALTER TABLE items ADD COLUMN unit TEXT NOT NULL DEFAULT ''"},
		{"min_count", "ALTER TABLE items ADD COLUMN min_count INTEGER NOT NULL DEFAULT 0"},
		{"category", "ALTER TABLE items ADD COLUMN category TEXT NOT NULL DEFAULT ''"},
		{"notes", "ALTER TABLE items ADD COLUMN notes TEXT NOT NULL DEFAULT ''"},
		{"image_path", "ALTER TABLE items ADD COLUMN image_path TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range migrations {
		if !existing[m.col] {
			if _, err := db.Exec(m.ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

// Functions for CRUD operations

func (db *DB) GetLocations() ([]Location, error) {
	rows, err := db.Query("SELECT id, name FROM locations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var locations []Location
	for rows.Next() {
		var loc Location
		if err := rows.Scan(&loc.ID, &loc.Name); err != nil {
			return nil, err
		}
		locations = append(locations, loc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return locations, nil
}

func (db *DB) GetLocation(id int) (*Location, error) {
	var loc Location
	err := db.QueryRow("SELECT id, name FROM locations WHERE id = ?", id).Scan(&loc.ID, &loc.Name)
	if err != nil {
		return nil, err
	}
	return &loc, nil
}

func (db *DB) AddLocation(name string) error {
	var exists int
	err := db.QueryRow("SELECT 1 FROM locations WHERE LOWER(name) = LOWER(?)", name).Scan(&exists)
	if err == nil {
		return ErrLocationExists
	}
	if err != sql.ErrNoRows {
		return err
	}
	_, err = db.Exec("INSERT INTO locations (name) VALUES (?)", name)
	return err
}

func (db *DB) RenameLocation(id int, newName string) error {
	var exists int
	err := db.QueryRow("SELECT 1 FROM locations WHERE LOWER(name) = LOWER(?) AND id != ?", newName, id).Scan(&exists)
	if err == nil {
		return ErrLocationExists
	}
	if err != sql.ErrNoRows {
		return err
	}
	_, err = db.Exec("UPDATE locations SET name = ? WHERE id = ?", newName, id)
	return err
}

// GetLocationImagePaths returns non-empty image paths for all items (active and removed) in locationID.
func (db *DB) GetLocationImagePaths(locationID int) ([]string, error) {
	rows, err := db.Query("SELECT COALESCE(image_path, '') FROM items WHERE location_id = ? AND COALESCE(image_path, '') != ''", locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return paths, nil
}

// DeleteLocation removes a location, its item_history rows, and its items atomically.
// item_history is deleted explicitly because its FK to items lacks ON DELETE CASCADE.
func (db *DB) DeleteLocation(id int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM item_history WHERE item_id IN (SELECT id FROM items WHERE location_id = ?)", id); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM locations WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

const itemSelectCols = "id, name, count, COALESCE(unit, ''), COALESCE(min_count, 0), COALESCE(category, ''), COALESCE(notes, ''), COALESCE(image_path, ''), location_id, created_at, deleted_at"

func scanItem(scanner interface{ Scan(...any) error }, item *Item) error {
	return scanner.Scan(
		&item.ID, &item.Name, &item.Count, &item.Unit, &item.MinCount,
		&item.Category, &item.Notes, &item.ImagePath, &item.LocationID, &item.CreatedAt, &item.DeletedAt,
	)
}

func scanItems(rows *sql.Rows) ([]Item, error) {
	var items []Item
	for rows.Next() {
		var item Item
		if err := scanItem(rows, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (db *DB) GetItems(locationID int) ([]Item, error) {
	rows, err := db.Query("SELECT "+itemSelectCols+" FROM items WHERE location_id = ? AND deleted_at IS NULL", locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}

func (db *DB) GetAllItemsForLocation(locationID int) ([]Item, error) {
	rows, err := db.Query("SELECT "+itemSelectCols+" FROM items WHERE location_id = ? ORDER BY created_at DESC", locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}

func (db *DB) GetItem(id int) (*Item, error) {
	var item Item
	row := db.QueryRow("SELECT "+itemSelectCols+" FROM items WHERE id = ?", id)
	if err := scanItem(row, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// AddItem inserts a new active item or merges count into an existing active item
// with the same case-insensitive name in locationID, recording an 'add' history entry.
func (db *DB) AddItem(name string, count int, locationID int) error {
	return db.AddItemWithDetails(name, count, locationID, ItemDetails{})
}

// AddItemWithDetails inserts a new active item with optional metadata, or merges count
// into an existing active item matching name and unit (case-insensitive) in locationID.
func (db *DB) AddItemWithDetails(name string, count int, locationID int, details ItemDetails) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existingID, existingCount, existingMinCount int
	var existingCategory, existingNotes, existingImagePath string
	err = tx.QueryRow(
		"SELECT id, count, COALESCE(min_count, 0), COALESCE(category, ''), COALESCE(notes, ''), COALESCE(image_path, '') FROM items WHERE LOWER(name) = LOWER(?) AND LOWER(COALESCE(unit, '')) = LOWER(?) AND location_id = ? AND deleted_at IS NULL",
		name, details.Unit, locationID,
	).Scan(&existingID, &existingCount, &existingMinCount, &existingCategory, &existingNotes, &existingImagePath)
	if err == nil {
		minCount := existingMinCount
		if details.MinCount > 0 {
			minCount = details.MinCount
		}
		category := existingCategory
		if details.Category != "" {
			category = details.Category
		}
		notes := existingNotes
		if details.Notes != "" {
			notes = details.Notes
		}
		imagePath := existingImagePath
		if details.ImagePath != "" {
			imagePath = details.ImagePath
		}
		if _, err = tx.Exec(
			"UPDATE items SET count = ?, min_count = ?, category = ?, notes = ?, image_path = ? WHERE id = ?",
			existingCount+count, minCount, category, notes, imagePath, existingID,
		); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'add', ?)", existingID, count); err != nil {
			return err
		}
		return tx.Commit()
	} else if err == sql.ErrNoRows {
		result, err := tx.Exec(
			"INSERT INTO items (name, count, unit, min_count, category, notes, image_path, location_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			name, count, details.Unit, details.MinCount, details.Category, details.Notes, details.ImagePath, locationID,
		)
		if err != nil {
			return err
		}
		newID, _ := result.LastInsertId()
		if _, err = tx.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'add', ?)", int(newID), count); err != nil {
			return err
		}
		return tx.Commit()
	}
	return err
}

// UpdateItem updates an active item's name, count, optional details, and (when locationID > 0) location,
// recording an 'update' history entry if a row was modified.
func (db *DB) UpdateItem(id int, name string, count int, locationID int, details ItemDetails) error {
	var res sql.Result
	var err error
	if locationID > 0 {
		res, err = db.Exec(
			"UPDATE items SET name = ?, count = ?, unit = ?, min_count = ?, category = ?, notes = ?, image_path = ?, location_id = ? WHERE id = ? AND deleted_at IS NULL",
			name, count, details.Unit, details.MinCount, details.Category, details.Notes, details.ImagePath, locationID, id,
		)
	} else {
		res, err = db.Exec(
			"UPDATE items SET name = ?, count = ?, unit = ?, min_count = ?, category = ?, notes = ?, image_path = ? WHERE id = ? AND deleted_at IS NULL",
			name, count, details.Unit, details.MinCount, details.Category, details.Notes, details.ImagePath, id,
		)
	}
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'update', ?)", id, count)
	}
	return err
}

// DeleteItem soft-deletes an active item and records a 'remove' history entry atomically.
func (db *DB) DeleteItem(id int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentCount int
	if err := tx.QueryRow("SELECT count FROM items WHERE id = ? AND deleted_at IS NULL", id).Scan(&currentCount); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'remove', ?)", id, currentCount); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE items SET deleted_at = CURRENT_TIMESTAMP WHERE id = ? AND deleted_at IS NULL", id); err != nil {
		return err
	}
	return tx.Commit()
}

// RestoreItem restores a soft-deleted item to active status and records a 'restore' history entry.
func (db *DB) RestoreItem(id int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentCount int
	if err := tx.QueryRow("SELECT count FROM items WHERE id = ? AND deleted_at IS NOT NULL", id).Scan(&currentCount); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE items SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL", id); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'restore', ?)", id, currentCount); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) IncreaseItemCount(id int) error {
	res, err := db.Exec("UPDATE items SET count = count + 1 WHERE id = ? AND deleted_at IS NULL", id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'increase', 1)", id)
	}
	return err
}

func (db *DB) DecreaseItemCount(id int) error {
	res, err := db.Exec("UPDATE items SET count = count - 1 WHERE id = ? AND deleted_at IS NULL AND count > 0", id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'decrease', 1)", id)
	}
	return err
}

// For the map view, perhaps get all locations with their items
type LocationWithItems struct {
	Location Location `json:"location"`
	Items    []Item   `json:"items"`
}

type ItemWithLocation struct {
	Item     Item     `json:"item"`
	Location Location `json:"location"`
}

type ItemHistory struct {
	ID        int    `json:"id"`
	ItemID    int    `json:"item_id"`
	Action    string `json:"action"`
	Quantity  int    `json:"quantity"`
	Timestamp string `json:"timestamp"`
	ItemName  string `json:"item_name"`
}

func (db *DB) GetAllLocationsWithItems() ([]LocationWithItems, error) {
	locations, err := db.GetLocations()
	if err != nil {
		return nil, err
	}

	var result []LocationWithItems
	for _, loc := range locations {
		items, err := db.GetItems(loc.ID)
		if err != nil {
			return nil, err
		}
		result = append(result, LocationWithItems{
			Location: loc,
			Items:    items,
		})
	}
	return result, nil
}

// GetLocationHistory returns the item_history activity log for all items in locationID, newest first.
func (db *DB) GetLocationHistory(locationID int) ([]ItemHistory, error) {
	rows, err := db.Query(`
		SELECT h.id, h.item_id, h.action, h.quantity, COALESCE(h.timestamp, ''), i.name
		FROM item_history h
		JOIN items i ON h.item_id = i.id
		WHERE i.location_id = ?
		ORDER BY h.timestamp DESC, h.id DESC`, locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var history []ItemHistory
	for rows.Next() {
		var entry ItemHistory
		if err := rows.Scan(&entry.ID, &entry.ItemID, &entry.Action, &entry.Quantity, &entry.Timestamp, &entry.ItemName); err != nil {
			return nil, err
		}
		history = append(history, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return history, nil
}

func scanItemsWithLocation(rows *sql.Rows) ([]ItemWithLocation, error) {
	var results []ItemWithLocation
	for rows.Next() {
		var item Item
		var loc Location
		err := rows.Scan(
			&item.ID, &item.Name, &item.Count, &item.Unit, &item.MinCount,
			&item.Category, &item.Notes, &item.ImagePath, &item.LocationID, &item.CreatedAt, &item.DeletedAt,
			&loc.ID, &loc.Name,
		)
		if err != nil {
			return nil, err
		}
		results = append(results, ItemWithLocation{
			Item:     item,
			Location: loc,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

const itemWithLocSelectCols = "i.id, i.name, i.count, COALESCE(i.unit, ''), COALESCE(i.min_count, 0), COALESCE(i.category, ''), COALESCE(i.notes, ''), COALESCE(i.image_path, ''), i.location_id, i.created_at, i.deleted_at, l.id, l.name"

func (db *DB) SearchItems(query string) ([]ItemWithLocation, error) {
	like := "%" + query + "%"
	rows, err := db.Query(`
		SELECT `+itemWithLocSelectCols+`
		FROM items i
		JOIN locations l ON i.location_id = l.id
		WHERE (i.name LIKE ? OR i.category LIKE ? OR i.notes LIKE ?) AND i.deleted_at IS NULL
		ORDER BY l.name, i.name`, like, like, like)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItemsWithLocation(rows)
}

// GetLowStockItems returns all active items whose count is at or below their configured min_count.
func (db *DB) GetLowStockItems() ([]ItemWithLocation, error) {
	rows, err := db.Query(`
		SELECT ` + itemWithLocSelectCols + `
		FROM items i
		JOIN locations l ON i.location_id = l.id
		WHERE i.min_count > 0 AND i.count <= i.min_count AND i.deleted_at IS NULL
		ORDER BY l.name, i.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItemsWithLocation(rows)
}

// CountLowStockItems returns the number of active items currently at or below their low-stock threshold.
func (db *DB) CountLowStockItems() (int, error) {
	var count int
	err := db.QueryRow("SELECT COUNT(*) FROM items WHERE min_count > 0 AND count <= min_count AND deleted_at IS NULL").Scan(&count)
	return count, err
}
