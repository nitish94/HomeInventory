# Developer & AI Agent Guide (`AGENTS.md`)

This document describes the architecture, invariants, and verification workflow for **Home Inventory** (`homeinventory`).

## Project Layout

| Path | Purpose |
| --- | --- |
| `main.go` | Entry point, `-addr`/`-open` flags, graceful shutdown, `//go:embed` templates, HTTP handlers, TOML/CSV export |
| `db/db.go` | SQLite initialization, schema migration, CRUD queries, and `item_history` logging |
| `templates/partials.html` | Shared CSS (`head_assets`) and sticky header (`navbar`) template definitions |
| `templates/*.html` | Page templates (`index`, `add_location`, `edit_location`, `add_item`, `edit_item`, `location_history`) |
| `main_test.go` | Handler, CRUD, TOML export, redirect safety, and `inventory.db` compatibility tests |
| `inventory.db` | Local SQLite database file created/used in the working directory at runtime |
| `go.mod`, `go.sum` | Go module (`homeinventory`, Go 1.19+, pure-Go SQLite via `github.com/glebarez/sqlite`) |

## Architecture & Key Invariants

### 1. Embedded Templates & Frontend
- Templates are embedded into the binary via `//go:embed templates/*.html` (`templateFS`) and parsed in `initTemplates()`.
- All pages share `{{template "head_assets"}}` and `{{template "navbar"}}` from `templates/partials.html`.
- Keep the UI self-contained: no external CSS/JS CDNs and no Node/npm build pipeline. Icons are inline stroke SVGs sized with `.icon` / `.icon-sm` / `.icon-lg`.
- `renderTemplate(w, name, data)` renders into a `bytes.Buffer` before writing headers so template errors return a clean HTTP `500`.

### 2. HTTP Routes & Security Rules
Registered on `http.DefaultServeMux` in `main()`:

| Route | Allowed Methods | Notes |
| --- | --- | --- |
| `/` | `GET` | Lists locations + active items; `?search=...` filters active items; `?low_stock=1` shows low-stock items |
| `/add-location` | `GET`, `POST` | Creates a location (`name` trimmed, required; returns `409` inline error on duplicate) |
| `/edit-location/{id}` | `GET`, `POST` | Renames a location (returns `409` inline error on duplicate) |
| `/delete-location/{id}` | `POST` only | Deletes location and cascades item/history cleanup (`405` on `GET`) |
| `/add-item/{locID}` | `GET`, `POST` | Adds item (`count >= 1`) or merges into active case-insensitive match |
| `/edit-item/{id}` | `GET`, `POST` | Updates `name`, `count >= 0`, optional metadata, and optional `location_id` |
| `/delete-item/{id}` | `POST` only | Soft-deletes item (`405` on `GET`) |
| `/restore-item/{id}` | `POST` only | Restores soft-deleted item (`405` on `GET`) |
| `/increase-item/{id}` | `POST` only | Increments active item count by 1 (`405` on `GET`) |
| `/decrease-item/{id}` | `POST` only | Decrements active item count down to 0 (`405` on `GET`) |
| `/location-history/{locID}` | `GET` | Shows all items (active + soft-deleted) and `item_history` activity log |
| `/export.toml` | `GET` | Exports active locations & items as `inventory.toml` |
| `/export.csv` | `GET` | Exports active locations & items as `inventory.csv` |
| `/uploads/{file}` | `GET` | Serves compressed `.jpg` item thumbnails from `uploads/` (`nosniff`, basename validated) |

- **State mutations must stay `POST`-only** with confirmation prompts on destructive actions in `templates/index.html`.
- **Open-redirect guard:** `redirectTarget(r)` only honors `redirect` values starting with `/` and not `//`, falling back to `/`.
- **TOML export:** Top-level TOML must be a struct/map, never a slice. `exportHandler` maps DB structs into `exportLocation` / `exportItem` DTOs with plain `string` timestamps (avoiding `sql.NullString` nested tables).

### 3. SQLite Schema & Database Invariants (`db/db.go`)
- `InitDB` calls `db.SetMaxOpenConns(1)` and executes `PRAGMA foreign_keys = ON`, `PRAGMA journal_mode = WAL`, and `PRAGMA busy_timeout = 5000`.
- Tables created in `Migrate()`:
  - `locations (id, name UNIQUE)`
  - `items (id, name, count, unit, min_count, category, notes, image_path, location_id, created_at, deleted_at)` — `FOREIGN KEY (location_id) REFERENCES locations(id) ON DELETE CASCADE` (with `ensureItemColumns()` adding optional columns via `ALTER TABLE` on older DBs)
  - `item_history (id, item_id, action, quantity, timestamp)` — `FOREIGN KEY (item_id) REFERENCES items(id)`
- **Soft deletes:** `DeleteItem` sets `deleted_at = CURRENT_TIMESTAMP` and logs `'remove'`; `RestoreItem` clears `deleted_at` and logs `'restore'`. Queries for active items (`GetItems`, `SearchItems`, `GetLowStockItems`, `CountLowStockItems`, `AddItemWithDetails`, `UpdateItem`, `IncreaseItemCount`, `DecreaseItemCount`) **must** filter `deleted_at IS NULL`.
- **Case-insensitive item merge:** `AddItemWithDetails` checks `LOWER(name) = LOWER(?) AND LOWER(COALESCE(unit, '')) = LOWER(?) AND location_id = ? AND deleted_at IS NULL` before deciding whether to increment or insert.
- **Cascading `DeleteLocation`:** `item_history.item_id` references `items(id)` without `ON DELETE CASCADE`, so `DeleteLocation` runs inside a transaction that deletes matching `item_history` rows first, then deletes the location (which cascades to `items`).
- **History actions:** `AddItem` (`'add'`), `IncreaseItemCount` (`'increase'`), `DecreaseItemCount` (`'decrease'`), `UpdateItem` (`'update'`), `DeleteItem` (`'remove'`), `RestoreItem` (`'restore'`).
- Always check `rows.Err()` after iterating `sql.Rows`.

## Verification Commands

Run all checks after modifying Go code or templates:

```powershell
go vet ./...
go test -v ./...
go build -o main.exe .
```

- Tests in `main_test.go` use isolated temporary SQLite files via `setupTestEnv(t)` and also run a read compatibility check (`TestExistingInventoryDBCompatible`) against `inventory.db` when present.
- `inventory.db` is intentionally kept tracked in the repository for testing across machines until the PostgreSQL migration; avoid committing compiled executables (`main.exe`, `homeinventory`).
