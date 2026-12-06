# Home Inventory

A fast, self-contained web application for tracking items across rooms, cabinets, or storage locations, backed by a local SQLite database.

## Features

- **Location management:** Create, rename, and delete storage locations.
- **Item tracking:** Add items with required name and quantity, optional unit (`pcs`, `kg`, `L`, `box`, etc.), low-stock alert threshold (`min_count`), category, notes, and optional picture (automatically compressed in the browser and on the server); adjust stock inline with `-` / `+` steppers or move items between locations.
- **Instant search & low-stock filter:** Search items by name, category, or notes across all locations, or click **Low Stock** to view every item at or below its threshold.
- **Dark & Normal mode:** Toggle light/dark theme from the top bar (`localStorage`-persisted).
- **History & Activity Log:** View item status (active/removed), restore deleted items, and browse a timestamped activity log (`add`, `increase`, `decrease`, `update`, `remove`, `restore`) per location.
- **TOML & CSV export:** Download your active inventory as `inventory.toml` (**Export TOML**) or `inventory.csv` (**Export CSV**).
- **Single binary & offline-ready UI:** HTML templates, styles, and SVG icons are embedded directly into the executable with zero external CDN or Node/npm dependencies.

## Quick Start

### Run the prebuilt binary (Windows)

```powershell
.\main.exe
```

Then open **http://127.0.0.1:8080** in your browser.

On first launch, if `inventory.db` does not exist in the current directory, the app creates it automatically and seeds sample data (`Kitchen` with `5` `Apples`).

### Command-line options

- `-addr`: HTTP listen address (default `127.0.0.1:8080`).
- `-open`: Automatically open the web UI in your default browser on startup.

```powershell
# Launch and open browser automatically
.\main.exe -open

# Allow access from other devices on your local network
.\main.exe -addr :8080
```

## Using the App

1. **Add a Location:** Click **Add Location** in the top bar (e.g., `Kitchen`, `Bedroom - Wardrobe`).
2. **Add Items:** Click **Add Item** inside a location card. Name and quantity are required; expand **More details (optional)** to set a unit, low-stock threshold, category, notes, or attach a picture (stored as a compressed JPEG thumbnail in `uploads/`). Adding an item matching an active item's name and unit in the same location (case-insensitive) increments its count.
3. **Adjust Quantities:** Use the `-` / `+` stepper on any item card.
4. **Edit or Move Items:** Click the pencil icon on an item to change its name, count, or move it to another location.
5. **View History & Restore:** Click **History** on a location card to inspect active/removed items, restore deleted items, and view the full activity log.
6. **Export Backups:** Click **Export TOML** (`inventory.toml`) or **Export CSV** (`inventory.csv`) in the top bar.

## Build & Test from Source

Requires **Go 1.19+** (pure Go SQLite driver—no CGO required).

```powershell
# Run tests
go test -v ./...

# Build Windows executable
go build -o main.exe .

# Or run directly without building
go run .
```

## Developer & AI Agent Documentation

See [AGENTS.md](AGENTS.md) for the codebase map, HTTP routes, SQLite schema invariants, and development conventions.
