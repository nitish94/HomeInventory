package db

import (
	"database/sql"

	_ "github.com/glebarez/sqlite"
)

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
	LocationID int            `json:"location_id"`
	CreatedAt  sql.NullString `json:"created_at"`
	DeletedAt  sql.NullString `json:"deleted_at"`
}

// InitDB opens the SQLite database at filepath and enables foreign key enforcement.
func InitDB(filepath string) (*DB, error) {
	db, err := sql.Open("sqlite", filepath)
	if err != nil {
		return nil, err
	}
	// Keep a single connection so SQLite PRAGMA settings apply consistently and avoid write-lock contention.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db}, nil
}

// Migrate creates the locations, items, and item_history tables if they do not exist.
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
	_, err := db.Exec(query)
	return err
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
	_, err := db.Exec("INSERT INTO locations (name) VALUES (?)", name)
	return err
}

func (db *DB) RenameLocation(id int, newName string) error {
	_, err := db.Exec("UPDATE locations SET name = ? WHERE id = ?", newName, id)
	return err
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

func scanItems(rows *sql.Rows) ([]Item, error) {
	var items []Item
	for rows.Next() {
		var item Item
		if err := rows.Scan(&item.ID, &item.Name, &item.Count, &item.LocationID, &item.CreatedAt, &item.DeletedAt); err != nil {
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
	rows, err := db.Query("SELECT id, name, count, location_id, created_at, deleted_at FROM items WHERE location_id = ? AND deleted_at IS NULL", locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}

func (db *DB) GetAllItemsForLocation(locationID int) ([]Item, error) {
	rows, err := db.Query("SELECT id, name, count, location_id, created_at, deleted_at FROM items WHERE location_id = ? ORDER BY created_at DESC", locationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanItems(rows)
}

func (db *DB) GetItem(id int) (*Item, error) {
	var item Item
	err := db.QueryRow("SELECT id, name, count, location_id, created_at, deleted_at FROM items WHERE id = ?", id).Scan(&item.ID, &item.Name, &item.Count, &item.LocationID, &item.CreatedAt, &item.DeletedAt)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// AddItem inserts a new active item or merges count into an existing active item
// with the same case-insensitive name in locationID, recording an 'add' history entry.
func (db *DB) AddItem(name string, count int, locationID int) error {
	// Check if an active item with the same name (case-insensitive) exists in this location
	var existingID int
	var existingCount int
	err := db.QueryRow("SELECT id, count FROM items WHERE LOWER(name) = LOWER(?) AND location_id = ? AND deleted_at IS NULL", name, locationID).Scan(&existingID, &existingCount)
	if err == nil {
		// Exists, update count
		_, err = db.Exec("UPDATE items SET count = ? WHERE id = ?", existingCount+count, existingID)
		if err != nil {
			return err
		}
		// Insert history
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'add', ?)", existingID, count)
		return err
	} else if err == sql.ErrNoRows {
		// Not exists, insert new
		result, err := db.Exec("INSERT INTO items (name, count, location_id) VALUES (?, ?, ?)", name, count, locationID)
		if err != nil {
			return err
		}
		newID, _ := result.LastInsertId()
		// Insert history
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'add', ?)", int(newID), count)
		return err
	} else {
		return err
	}
}

// UpdateItem updates an active item's name, count, and (when locationID > 0) location,
// recording an 'update' history entry if a row was modified.
func (db *DB) UpdateItem(id int, name string, count int, locationID int) error {
	var res sql.Result
	var err error
	if locationID > 0 {
		res, err = db.Exec("UPDATE items SET name = ?, count = ?, location_id = ? WHERE id = ? AND deleted_at IS NULL", name, count, locationID, id)
	} else {
		res, err = db.Exec("UPDATE items SET name = ?, count = ? WHERE id = ? AND deleted_at IS NULL", name, count, id)
	}
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'update', ?)", id, count)
	}
	return err
}

// DeleteItem soft-deletes an active item and records a 'remove' history entry.
func (db *DB) DeleteItem(id int) error {
	// Get current count before soft-deleting
	var currentCount int
	err := db.QueryRow("SELECT count FROM items WHERE id = ? AND deleted_at IS NULL", id).Scan(&currentCount)
	if err != nil {
		return err
	}
	// Insert history
	_, err = db.Exec("INSERT INTO item_history (item_id, action, quantity) VALUES (?, 'remove', ?)", id, currentCount)
	if err != nil {
		return err
	}
	// Soft delete
	_, err = db.Exec("UPDATE items SET deleted_at = CURRENT_TIMESTAMP WHERE id = ? AND deleted_at IS NULL", id)
	return err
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

func (db *DB) SearchItems(query string) ([]ItemWithLocation, error) {
	rows, err := db.Query(`
		SELECT i.id, i.name, i.count, i.location_id, i.created_at, i.deleted_at, l.id, l.name
		FROM items i
		JOIN locations l ON i.location_id = l.id
		WHERE i.name LIKE ? AND i.deleted_at IS NULL
		ORDER BY l.name, i.name`, "%"+query+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []ItemWithLocation
	for rows.Next() {
		var item Item
		var loc Location
		err := rows.Scan(&item.ID, &item.Name, &item.Count, &item.LocationID, &item.CreatedAt, &item.DeletedAt, &loc.ID, &loc.Name)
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
