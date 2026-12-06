# Home Inventory

A fast, self-contained web application for tracking items across rooms, cabinets, or storage locations, backed by a local SQLite database.

## Features

- **Location management:** Create, rename, and delete storage locations.
- **Item tracking:** Add items with quantities, adjust stock inline with `-` / `+` steppers, edit names/counts, or move items between locations.
- **Instant search:** Search items by name across all locations while adjusting counts right from search results.
- **History & Activity Log:** View item status (active/removed) and a timestamped activity log (`add`, `increase`, `decrease`, `update`, `remove`) per location.
- **TOML export:** Download your active inventory as a clean `inventory.toml` file via **Export TOML**.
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

To allow access from other devices on your local network:

```powershell
.\main.exe -addr :8080
```

## Using the App

1. **Add a Location:** Click **Add Location** in the top bar (e.g., `Kitchen`, `Bedroom - Wardrobe`).
2. **Add Items:** Click **Add Item** inside a location card. Adding an item whose name matches an active item in the same location (case-insensitive) increments its count.
3. **Adjust Quantities:** Use the `-` / `+` stepper on any item card.
4. **Edit or Move Items:** Click the pencil icon on an item to change its name, count, or move it to another location.
5. **View History:** Click **History** on a location card to inspect active/removed items and the full activity log.
6. **Export Backup:** Click **Export TOML** in the top bar to download `inventory.toml`.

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
