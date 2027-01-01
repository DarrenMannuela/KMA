# KMA

Go/Gin REST API for KMA's internal operations — order entry, deliveries,
invoicing, client catalogues with year-by-year pricing, and production/
operation cost tracking ("Kas Bon"). SQLite via GORM, no ORM magic beyond
that: it's a straightforward CRUD backend for a small internal team, not
a public product.

It does **not** handle authentication itself — see [Auth](#auth) below.

## What's in here

```
cmd/server/main.go        entrypoint: routes, middleware wiring, :8000
internal/handler/         one file per entity, plain CRUD + a few
                           entity-specific endpoints (grouped views,
                           photo upload, by-client/by-order filters)
internal/middleware/      RequireAuth — validates the session cookie
                           against KMA-Auth on every request
internal/database/        AutoMigrate (schema) / DropAllTables (dev only)
dto/                      GORM models — one struct per table, FKs and
                           cascade behavior declared via gorm tags
api/kma.yaml              OpenAPI 3.0 spec, served at /docs/kma.yaml
                           and rendered at /swagger
backup/                   backup.sh + crontab for the backup container,
                           restore.sh to put a backup back, and the
                           Dockerfile of the small image (sqlite3, cron)
                           the backup and sqlite-db containers run on
arsip/                     (made by the server) each finished year as Excel,
                           CSV and a database, see Yearly files
update.sh                 back up, then rebuild and restart this stack
Dockerfile                two-stage build (CGO needed for mattn/go-sqlite3)
docker-compose.yaml       sqlite-db + backend + backup, on kma_network
.env.example              the settings, copy to .env
```

Not in the repository (git-ignored, customer data): `db_data/` (the
database), `uploads/` (client-item photos), `backups/`, `arsip/` (the
yearly files), and `.env`.

## Data model

Twenty-five entities, each with its own handler file in `internal/handler/`:

- **Orders → Items → Invoice** — an order carries line items and gets
  invoiced (dp/pelunasan split, tracked via `Invoice.Type`).
- **Delivery → DeliveryItem** — what's on a DO or Surat Jalan, separate
  from what was ordered. Whether it has arrived is the order's
  `delivered_at`.
- **Quotation → QuotationItem** — a price offer to a client before there's an
  order, and which order it became (`order_id`).
- **DeliveryPhoto** — photos of a delivery's signed DO or Surat Jalan.
- **Client → ClientContact → ClientItem → ClientItemPrice** — each
  client has its own independent item catalogue (no shared master
  price list) with full year-by-year price history per item.
- **FinanceHeader → ProductionItem / OperationItem** — one shared
  parent ("Kas Bon") for two kinds of cost lines; a Kas Bon can hold
  both. Each line can point at the order it was for (`order_id`, kept
  in step when an order is renamed, cleared when it's deleted).
  Production quantities are decimals (2.5 meters).
- **Budget** (a monthly limit per scope and category) and
  **RecurringCost** (rent, salaries… posted once a month as one Kas Bon).
- **Reminder** — something to follow up, written by hand on the dashboard: a
  text, a day if it has one (`due`), the order it's about if any (`order_id`,
  cleared when that order is deleted), who wrote it, and who ticked it off
  and when.
- **BuktiKasHeader → BuktiKasItem** — cash received, line by line; a line
  can point at the order it was for.
- **Supplier → SupplierMaterial → SupplierMaterialColor**, and
  **SupplierDocument** — each supplier has its own catalogue: materials
  (with a current price) and each material's colours, plus its catalogue
  or price-list files (PDF or photos), all cascade-deleted with it.
- **DeletedRecord** — what a delete of an order, invoice, delivery, delivery
  line, delivery photo, quotation, client, supplier or reminder removed, kept 30 days so Undo can put it back (see
  `TrashHandler.go`).

Most `id` columns are client-chosen sequential strings (e.g.
`"003/KMA/26"`), not auto-increment — so every create/rename path has
to precheck for collisions and every update anchors its `WHERE` to the
*old* id (see comments in the handlers; this was the source of a few
now-fixed silent-no-op bugs where a rename would update zero rows).

**How the database is opened** (`internal/handler/Connection.go`): a pool of
4 connections in WAL mode, so a page's parallel reads run side by side
instead of one after another, while SQLite still lets one write in at a
time. Transactions take the write lock when they begin (`_txlock=immediate`)
and a write waits up to 5s for it (`_busy_timeout`), so two saves at once
queue rather than failing as "database is locked". `_synchronous=NORMAL`
(safe with WAL) saves a disk flush per commit. Only queries slower than
500ms, and real errors, are logged. Gin runs in release mode in the image
(`GIN_MODE=release`).

**SQLite version.** The driver (`github.com/mattn/go-sqlite3`) carries its own
copy of SQLite, so the SQLite in use is whatever the driver version bundles;
the server logs it at start (`SQLite 3.53.4`). It must be 3.51.3 or later:
older versions have the "WAL-reset" bug, a rare race between a checkpoint and
a write that can silently corrupt a WAL database opened by several
connections at once — exactly how this server runs (a pool of 4, plus the
backup's `sqlite3`). Driver v1.14.22 bundled 3.45.1; v1.14.52 bundles 3.53.4.
`TestDatabaseUpkeep` fails if a downgrade ever brings an affected version
back. See https://sqlite.org/news.html (3.51.3) and Tailscale's write-up,
https://tailscale.com/blog/sqlite-wal-reset-bug.

**Planner statistics.** SQLite picks indexes better with table statistics
(`sqlite_stat1`), which nothing used to gather. The server runs
`PRAGMA optimize=0x10002` at start (a few milliseconds), plain
`PRAGMA optimize` every 6 hours and once more before it closes the database,
as https://sqlite.org/pragma.html#pragma_optimize recommends; each run only
re-analyses tables that changed enough to matter. A failure is only logged.

**Indexes.** Every foreign-key column has an index, so deleting a parent
(which clears or cascades into its children) looks the children up instead
of reading the whole table; `deliveries.client_contact_id` was the one
missing (deleting a contact read every delivery). Start-up's AutoMigrate adds
it; nothing else in the table changes.

## API

Base path `/api/v1`, one route group per entity (see `cmd/server/main.go`
for the full table) — standard `GET` (list + by-id), `GET .../grouped`
or `.../by-<parent>` for pre-joined views, `POST`, `PATCH`, `DELETE`.
`PATCH` handlers only touch fields actually present in the request body,
so a partial update never zeroes out the rest of the row.

Kas Bon and Bukti Kas (`/finance-header`, `/production-item`,
`/operation-item`, `/bukti-kas-header`, `/bukti-kas-item`) are read-only
routes: they're written only through `/finance/batch` and
`/bukti-kas/batch`, so their rules (real orders and Kas Bons, invoices
paid, history) live in one place.

- `GET /api/v1/healthz` — unauthenticated, just proves the process is up.
  Deliberately outside the auth boundary: mixing "is the backend alive"
  with "is this caller logged in" is what caused the frontend's health
  badge to read "offline" for what was actually just a logged-out
  session.
- `POST /api/v1/finance/batch` — any set of Kas Bon changes in one
  transaction: new Kas Bons, lines to create, update (whitelisted fields)
  or delete, header date/description edits. All or nothing; the response
  carries every changed or deleted row as it was, which is what the
  frontend's undo sends back. A Kas Bon left without lines is removed.
  Each Kas Bon and supplier a batch names is checked once, not once per
  line, so a pasted sheet of hundreds of lines saves in a few queries.
- `POST /api/v1/client-catalogue/batch` — changes to one client's
  catalogue in one transaction: items found by name and size or added
  (with their prices), prices set or removed for a year, items removed.
  Every item and price must belong to that client. The response has what
  was created and each touched price as it was, for undo.
- `/api/v1/supplier-material` (CRUD + `/by-supplier`) and
  `/api/v1/supplier-material-color` (CRUD + `/by-material`, `/grouped`) —
  one supplier's materials, colours and current price per material, which
  the frontend's Kas Bon colour picker and swatch read for every supplier
  (SAI's included). A colour's `unavailable` (default `false`) marks one
  the supplier no longer has: it stays in the catalogue, since old Kas Bon
  lines name it, but the picker won't offer it. `GET /supplier-document/by-supplier`,
  `POST /supplier/:id/document` and `DELETE /supplier-document/:id` hold
  its catalogue/price-list files (PDF, JPG or PNG, 20MB each).
  `/api/v1/supplier-design` (CRUD + `/by-supplier`) holds a bordir or sablon
  supplier's designs (name, placement, size, price per piece, notes); each
  design's photo goes up with `POST /supplier-design/:id/photo` (form field
  `photo`, a real JPG or PNG up to 10MB, checked the same way as catalogue
  files) into `uploads/supplier-designs`, and comes off with
  `DELETE /supplier-design/:id/photo` or when the design is deleted. A name,
  placement and size can only appear once per supplier. Undoing a supplier's
  delete brings its designs back too. A catalogue upload is checked by what it contains, not its name: a renamed file that isn't
  really a PDF/JPG/PNG, a PDF missing its end (cut off while downloading),
  and a photo that won't decode fully are refused with a `400` saying what
  to do.
- An order's delivery deadline: `orders.deadline`, a date or `null` (most
  orders have none). `POST /order` and `PATCH /order/:id` take `deadline`;
  `{"deadline": null}` clears it. Start-up's AutoMigrate adds the column;
  nothing else in the table changes. Changes to it are in the order's
  history like any other field.
- When an order was delivered: `orders.delivered_at`, a date or `null`
  (not yet). Staff set it: `PATCH /order/:id` with `{"delivered_at": "…"}`
  marks it, another date moves it and `null` takes it off. Making a DO or
  Surat Jalan never sets it. A cancelled order answers `409`. Changes to it
  are in the order's history. The first start-up with this version adds the
  column and, in the same transaction, marks the orders that counted as
  delivered under the old rule (every piece on a DO, none dated ahead) with
  their last DO's date; it runs once (`addDeliveredAt` in
  `internal/database/automigrate.go`, tested in `TestOldOrdersKeepDelivered`
  and `TestOrderDelivered`).
- The day on a DO or Surat Jalan: `PATCH /delivery/:id` with `{"date": "…"}`
  moves it, as often as needed, each change in the delivery's history. It
  can't be emptied (`null`) or fall outside 2000-2100, which answers `400`
  and saves nothing; the same for a new delivery's date. It never touches
  the order's `delivered_at` (tested in `TestDeliveryDayMoves`).
- An order with its items in one go: `POST /api/v1/order` also takes an
  optional `items` list, `[{"item_name", "size", "amount", "price"}]`, up to
  500 lines ("Order again" in the frontend sends it). The order and its
  items are saved in one transaction, so a refused line leaves no empty
  order behind. The same rules as `POST /item` apply; the server works out
  each `sub_total`, and joins lines with the same name, size and price into
  one. Without `items` it works as before.
- An order's work sheet (SPK): `orders.work_notes` (text, up to 5000
  characters) and `orders.work_designs` (a list of `supplier-design` ids, or
  `null` for "the ones its Kas Bon lines name", which the frontend works
  out). `PATCH /order/:id` takes both, and `null` clears either. A design
  deleted since is simply not shown.
- `/api/v1/quotation` (`GET`, `GET/PATCH/DELETE /:id`, `POST`) holds price
  offers: `id`, `client_id` (optional), `company`, `attention`, `date`,
  `valid_until`, `notes` (the terms), `declined_at`, `order_id` and `items`
  (`item_name`, `size`, `amount`, `price`, up to 500, always sent and
  returned in order). In `PATCH`, `items` replaces every line, and with
  `updated_at` (as it was read) a save over someone else's is a `409`. One
  that became an order can't be changed (`409`).
- **A quotation becomes an order** through `POST /order` with
  `quotation_id`: the order, its items and the link are saved in one
  transaction, and a quotation that already has an order is a `409`. The
  order's history says which quotation it came from. Deleting that order
  clears the link, and Undo puts it back.
- `/api/v1/delivery-photo`: `GET` lists every photo (`?delivery_id=` for one
  delivery's), `POST` takes a form with `delivery_id` and `photo` (a real JPG
  or PNG up to 10MB, checked like the other photos, at most 20 per
  delivery) and `DELETE /:id` takes one off, with Undo. Files are in
  `uploads/delivery-photos`, named at random. A deleted photo's file stays
  while Undo or a deleted delivery could still bring it back; the server
  removes the ones nothing can show again when it starts
  (`SweepDeliveryPhotos`), and never one from the last day.
- Cancelling an order: `PATCH /api/v1/order/:id` with `{"cancelled_at": "<time>", "cancel_reason": "…"}`
  sets `orders.cancelled_at` / `cancel_reason` and, in the same transaction,
  turns the order's `unpaid` invoices to status `cancelled` (paid ones are
  left alone). `{"cancelled_at": null}` reactivates it: the reason is
  cleared and its `cancelled` invoices go back to `unpaid` (then `paid` if
  their Bukti Kas lines already cover them). While cancelled, an invoice
  stays `cancelled` whatever happens to its lines. `POST
  /api/v1/invoice` for a cancelled order is refused with `409`.
- Items and invoices stay in line: `POST`/`PATCH`/`DELETE /api/v1/item` recompute
  the order's invoices (total, `down_payment`, `remaining`, `ar_receivable`)
  in the same transaction as the item change, so a failure part way never
  leaves an invoice total that disagrees with its items. Items of a cancelled order can't be changed, and a
  delivery can't be made for one (`409`).
- The money rules for that (`syncOrderInvoices`, tested one by one in
  `internal/handler/money_rules_test.go`): the total is the items' sum; an
  unpaid DP keeps its percentage, rounded to the rupiah; a **paid DP keeps
  the amount it collected**, whatever the items do; a Pelunasan takes the
  DP's amount off, but never more than the total; what's left and what's
  owed never go below 0, and a discount bigger than what's left is kept as
  typed while nothing is owed. A full invoice (a DP invoice at 0%) follows
  the items, minus its discount. Until 23 Dec 2026 a paid DP was capped at
  the total and saved so: removing an order's only item (to retype it, say)
  set the paid DP to 0 for good, which made it a paid full invoice, and the
  Pelunasan then asked for the whole amount again. No live invoice had been
  hit by it.
- A Bukti Kas line can carry `invoice_id`: that invoice is then `paid`, with
  `paid_date` the Bukti Kas date (the earliest, if several lines pay it).
  Only an unpaid invoice of the line's order can be linked (the line takes
  the invoice's order). Unlinking, deleting the line or its Bukti Kas makes
  the invoice `unpaid` again, and `PATCH /invoice` can't set it unpaid while
  a line pays it (`409`). Renaming an invoice moves the link, moving it to
  another order takes the lines paying it along, and deleting it clears
  it. Renaming or deleting an order carries its Bukti Kas lines along
  like its Kas Bon lines (and Undo relinks them).
- `/api/v1/invoice-sheet?invoice_id=…` holds one invoice's item-table
  layout and formatting, shared by everyone: `GET` answers `settings: null`
  until something is saved, `PUT` saves `{"settings": {...}}` (an object up
  to 64KB, for an invoice that exists). Stored in `invoice_sheets`. A query
  parameter rather than a path segment, since invoice ids contain slashes.
  A `PUT` whose every part is empty deletes the row instead (answering
  `settings: null`), so an invoice back at the defaults stores nothing.
  Renaming an invoice moves its row to the new id in the same transaction.
  Deleting an invoice or its order deletes its row too, keeping it in the
  bin snapshot so Undo restores it. Start-up removes any row whose invoice
  no longer exists.
- `/api/v1/print-layout` holds how each printed document is laid out, one
  for everyone per document: `GET` lists the saved ones, `PUT
  /print-layout/:type` (`invoice`, `kwitansi`, `sj`, `do`, `spk` or
  `sph`, the quotation) saves
  `{"settings": {...}}` (an object, up to 8KB; the frontend fills in and
  limits each value), and `DELETE /print-layout/:type` goes back to the
  document's built-in layout. Stored in `print_layouts`.
- Deleting an order, invoice, delivery, delivery line, delivery photo,
  quotation, client, supplier or reminder still answers `204`, now with an `X-Restore-Id` header (the frontend's
  delete toast offers Undo whenever it's there, so a deleted DO/SJ line now
  gets Undo with no frontend change). `POST /api/v1/trash/:id/restore`
  puts the record back with everything the delete took along (an order's
  items, invoices and deliveries, and its Kas Bon and reminder links; a client's contacts
  and catalogue, and the orders and deliveries it was linked to) in one
  transaction. It answers `409` when something with the same number was
  added since, or an invoice's order (a delivery line's delivery) is gone,
  and `404` once restored.
- **A supplier on Kas Bon lines isn't deleted.** Kas Bon lines keep their
  supplier (deleting a supplier must never delete money records), so
  `DELETE /supplier/:id` answers `409` "This supplier is on Kas Bon lines, so
  it can't be deleted. Move those lines to another supplier first." It used
  to be a bare `500` "A database error occurred".
- **Delivery lines** (`/delivery-item`) follow the order items' rules: a
  quantity of 1 to 1,000,000 (`400`), and no new line on the delivery of a
  cancelled order (`409`, as for new deliveries; existing lines can still be
  edited and deleted).
- **Reminders** (`/api/v1/reminder`, `ReminderHandler.go`). What: the team's
  list of things to follow up, one list for everyone. How:
  - `GET` lists what's still to do, soonest first (those without a day last),
    then what was ticked off in the last 30 days, latest first. Older ones
    stay in the table, unlisted.
  - `POST` takes `text` (required, up to 300 characters), `due`
    (`"2026-12-31"` or null) and `order_id` (or null). Who wrote it and when
    come from the session, never from the request. An order that doesn't
    exist is refused.
  - `PATCH /:id` changes only the fields sent. `{"done": true}` ticks it off
    with the time and the account; `false` puts it back. When two people tick
    the same one, the first is kept.
  - `DELETE /:id` goes through the 30-day bin like the others. Restored after
    its order was deleted, it comes back without the order.
- `GET/PUT /api/v1/budget`, `/api/v1/recurring-cost` (CRUD) and
  `POST /api/v1/recurring-cost/post-month` (adds the month's Kas Bon;
  posting a month twice adds nothing).
  - **A posted line deleted afterwards** makes its cost due again: `GET`
    shows its `last_posted` as `""`, and posting the month again adds that
    cost (only it). It stayed "posted", so the month was quietly short.
    Lines carry no link to their cost, so a line counts as the cost's when a
    Kas Bon dated that month has an operation line with its category and
    description, whatever its price (`recurringLineGone`).
  - `post-month` takes an optional `description` for the new Kas Bon (the
    frontend sends "BIAYA RUTIN DESEMBER 2026" in the app's language);
    without one it stays "RECURRING COSTS 2026-12".
  - **Editing a cost** (`PATCH`) writes only the `category`,
    `description`, `price` and `active` sent, in one transaction; a cost
    deleted meanwhile answers `404` and isn't brought back. `last_posted`
    is set by `post-month` alone: the editor sends back the copy it
    loaded, and one loaded before a month was posted set it back, so that
    month got the cost twice. A price is at most a cost line's
    (100,000,000,000).
- **Client names** are tidied on create and update (no spaces around them,
  one space between words: `tidyName`), and a name another client already
  has, ignoring case and spacing, is refused with `409` "This client
  already exists": "  pt abc  " or "PT  ABC" used to save as a second
  client that looked the same everywhere (a browser shows runs of spaces as
  one). There's no unique index on the name (older data may hold
  duplicates, some with extra spaces), so `clientNameTaken` compares the
  tidied names in Go, inside the transaction that saves the name: two
  people adding (or renaming to) the same client at once make one. A name that's empty once tidied (only spaces, or
  none) is refused with `400` "A client needs a name"; it was saved as a
  blank client.
- `/docs/kma.yaml` + `/swagger/*` — OpenAPI spec and Swagger UI.
- `/uploads/client-items/*` — catalogue photos, gated by the same
  `RequireAuth` as the API itself (not a public static folder). A photo
  address carries `?v=<upload time>`, and those answers are sent with
  `Cache-Control: private, max-age=31536000, immutable`: a replaced photo
  gets a new address, so the browser never re-asks for one it has. A
  client-item photo (`POST /client-item/:id/photo`) is checked by what it
  contains, like design photos and catalogue files: a renamed or damaged
  file is a `400` saying what to do. The photo is named after the item's
  id. Deleting an item, design or document removes its file only after its
  row is gone, and a photo replaced by one of another type (a PNG by a JPG)
  is removed only once the new one is saved and recorded.
- **Catalogue rows aren't added twice.** A supplier's material (name and
  brand) or design (name, placement and size), and a client's catalogue
  item (name and size), are refused with `409` when one like it is there,
  on create or rename, an empty field and none (`null`) counting as the
  same. The unique indexes alone let these in: SQLite lets any number of
  `NULL`s into a unique index, and the forms send `null` for an empty
  brand, placement or size. The check runs in the transaction that saves
  the row (`duplicateRow`).
- **Errors on create.** A `POST` that collides with an existing number or
  unique name answers `409` (the frontend's "take the next number" retry
  relies on it); one that links to something missing (a deleted client, say)
  answers `400`; anything else is a `500`, logged on the server. Before, every
  failed create read as "already exists". The single-line saves without a
  duplicate to report (delivery lines, client contacts) answer the same `400` "It points at a record that no
  longer exists. Refresh the page and try again." for a missing link — a line
  saved under a Kas Bon someone else just deleted, say — instead of a `500`
  (`writeError` in `helper.go`).
- **Error messages are English;** the frontend shows each in the app's
  language by looking it up word for word in
  `KMA-Frontend/src/i18n/locales/{en,id}/server-errors.json` (unlisted ones
  show in English). A new or reworded message needs its line in both files.
- **Guard rails on what's typed** (`internal/handler/helper.go`). A document
  number (order, invoice, delivery, Kas Bon, Bukti Kas) is trimmed and may
  only use letters, digits, spaces and `. / _ ( ) -`, up to 40 characters:
  it goes into web addresses and file names, and a `%` in one made its page
  impossible to open. An order item's quantity is 1 to 1,000,000 and its
  price 0 to 1,000,000,000, and its `sub_total` is always worked out here as
  quantity × price (whatever the request says), so an invoice total can't
  drift from its items. A production line's quantity is above 0 and at most
  1,000,000 at a price of 0 to 1,000,000,000; an operation or Bukti Kas line
  is 0 to 100,000,000,000; a catalogue price 0 to 1,000,000,000; an invoice's
  down payment and discount 0 to 100,000,000,000. Under these limits every
  sum stays exact in the browser. Anything outside is a `400` saying the
  rule; a batch with one bad line saves nothing.
- **Request size.** Every request body is capped at 25MB (nginx's own limit),
  so an oversized one is refused before it's read into memory.

### Several people at once

Staff work on the same orders and invoices at the same time, so each rule
that depends on other rows is checked inside the write's own transaction.
SQLite is opened with `_txlock=immediate`, so a transaction holds the write
lock from its start and two of them can't both pass a check and then both
write. `internal/handler/concurrency_test.go` covers these.

- **Updates write only the fields sent.** `PATCH` on an item, delivery,
  delivery line, order, client and supplier re-reads the row in the
  transaction and writes just the columns in the request (as do Kas Bon and
  Bukti Kas line edits in their batches). An item's `sub_total` is worked out in SQL from the row as
  it is then (`amount * ?` when only the price is sent), so two people
  changing the quantity and the price at once keep both. In
  `/finance/batch` and `/bukti-kas/batch`, `header_update` entries carry
  only what changes (`{"id", "date"?, "description"?}`).
- **Something renamed or deleted meanwhile** answers `409` "Someone else
  renamed or deleted this in the meantime. Refresh the page and try again."
  (an update that matched no row, or a row gone before it could be read
  back), instead of a `500`.
- **One DP and one Pelunasan per order.** `POST /invoice`, a `PATCH` that
  changes an invoice's order or type, and restoring an invoice from the bin
  answer `409` "Order … already has a DP invoice (…). Open that one
  instead." when the order has one of that type. `type` must be `DP` or
  `Pelunasan` (`400`). A new invoice for an order with items is worked out
  from the items at the moment it's saved (`syncOrderInvoices`), whatever
  totals the request carried.
- **Invoice status.** An invoice is set `unpaid` or `paid` (`400` "Invoice
  status must be unpaid or paid" otherwise; a new one with none is
  `unpaid`): `cancelled` comes and goes only with its order. Setting a
  status re-checks a cancelled order inside the transaction, and a paid
  invoice can't be set unpaid while a Bukti Kas line pays it (`409`). A Bukti Kas line can't be linked to an invoice that
  other lines already pay in full.
- **Instalments through Bukti Kas.** Several Bukti Kas lines can pay one
  invoice. After every change to the lines linked to an invoice,
  `reconcileInvoicePayments` adds up their prices: the invoice is paid only
  once they reach what it asks for (`invoiceDue`), dated by the latest
  line's Bukti Kas, and unpaid otherwise (so removing the line that
  completed it makes it unpaid again). A single line used to mark the whole
  invoice paid whatever its amount. While lines are paying it, marking it
  paid by hand is refused with `409` "This invoice is being paid in parts
  by Bukti Kas lines. Record the rest there." (tested in
  `TestBuktiKasPaysInvoiceInParts`).
- **A line-paid invoice follows its amount.** After an invoice edit (a DP's
  percentage, a discount) and after the order's items change
  (`syncOrderInvoices`), `reconcileOrderPayments` re-checks the order's
  invoices that Bukti Kas lines pay: raised past what the lines add up to,
  one is unpaid again; lowered back, it's paid, dated by its last line. It
  stayed paid at the new amount, and the gap counted as cash in. Invoices
  without lines (paid by hand) aren't touched, and nothing is written when
  the status and date already match (tested in
  `TestLinePaidInvoiceFollowsItsAmount`).
- **An invoice edit brings the order's invoices in line.** After a `PATCH`
  that touches an invoice's sums (total, DP, discount, remaining, AR, type
  or order), `followOrderAmounts` runs `syncOrderInvoices` for the order
  (only when it has items, as on create), so a Pelunasan asks for what's
  left after its DP's new amount; it kept the old DP, and a Bukti Kas line
  for the new amount left it unpaid. A discount saved on a DP or Pelunasan
  is copied to the other of the pair (`shareDiscount`, in its history as
  "recalculated"), since the DP's paper prints PELUNASAN less it (tested in
  `TestPelunasanFollowsItsDP`).
- **Deliveries stop at what was ordered.** Adding a delivery line, changing
  one, moving a delivery to another order, or restoring a delivery or line
  from the bin answers `409` "Order … has 50 of KAOS - L, and this would
  deliver 60 in all. Lower the quantity." when the order's delivered total
  of that item and size would pass its ordered quantity. It only refuses a
  change that adds to the total, and only for items the order has.
- **Kas Bon lines name a real order and Kas Bon.** A production or
  operation line created or patched with an `order_id` that doesn't exist
  is refused (`400` "Order … doesn't exist"), as is one under a Kas Bon
  that's gone (`400` "Kas Bon … doesn't exist"); the batch then saves
  nothing. Editing a line someone deleted answers `404` and doesn't bring
  it back.
- **Invoice formatting.** `PUT /invoice-sheet` takes an optional `base`:
  the `updated_at` the client last loaded (`null` when nothing was saved
  yet). If the row has changed since, it answers `409` with the message
  "Someone else changed this invoice's formatting meanwhile. Their version
  is shown now; make your change again." and the current `settings` and
  `updated_at`, which the frontend shows. Without `base` it saves as
  before.
- **Others' changes at once.** `GET /api/v1/events` is a live stream that
  tells every open tab the moment anything is saved, so it can fetch again;
  see "Others' changes reach every open tab at once" below.
- **Who has what open.** `POST /api/v1/presence` with
  `{"tab": "<the tab's random id>", "kind": "invoice"|"delivery"|"order", "id": "…", "editing": true|false}`
  says where one browser tab is (no `kind`: on no record, or leaving) and
  answers `{"others": [{user_id, name, kind, id, editing, since}]}`:
  everyone else's open records, the caller's own tabs left out, one entry
  per person and record. Tabs report every 15 seconds; an entry not
  reported for 45 seconds is dropped. A report that changes what the others
  see (a record opened or left, editing started or stopped) is announced to
  every open tab at once (`event: presence`, see "Others' changes reach
  every open tab at once"), so they ask again; a check-in that changes
  nothing stays quiet. Kept in memory only
  (`PresenceHandler.go`), at most 20 tabs per person. The name is the
  account's name from the auth service, or the email's first part.
- **Who changed what.** Every change to an order (and its items), an invoice
  or a delivery (and its lines) is written to `change_logs` in the same
  transaction as the change, so a refused or failed save leaves no entry and
  a saved one always has one. An entry is who (the auth service's
  `user_id` and name, kept as they were), when, an action and the fields
  that changed as `{field, from, to}` with JSON values: `created`, `updated`,
  `renamed`, `cancelled` / `reactivated` (on the order, and on each unpaid
  invoice that went with it), `deleted`, `restored` (Undo), `line_added` /
  `line_changed` / `line_removed` / `line_restored` (the line's name in
  `subject`), `formatted` (an invoice's print formatting) and `recalculated`
  (an invoice's total and DP following the order's items). An invoice paid
  or unpaid by linking a Bukti Kas line in Finance is an `updated` of its
  `status` and `paid_date`, under the person who linked it. A client or
  contact is stored by name, not number. One person's changes of the same
  kind to the same line a moment apart (under 2 minutes) fold into one
  entry, keeping the first "from"; a field changed back to where it started
  drops out, and an edit undone altogether leaves nothing. A renamed record
  takes its history to the new number; a deleted one keeps it, so Undo
  brings it back with its history.
  **Kas Bon and Bukti Kas** (`kind` `kas_bon`, `bukti_kas`; since 29 Dec
  2026) are written once at the end of their batch, from its result
  (`FinanceHistory.go`, tested in `finance_history_test.go`). A new one is
  one `created`, however many lines it has. After that `line_added` (more
  than 10 at once: one `lines_added` with the number in `subject`),
  `line_changed`, `line_removed` and `updated` (date, description); a line
  moved to another Kas Bon is removed from one and added to the other. One
  deleted with its last line is a `deleted` with its date, description and
  total. Suppliers are stored by name, and the amount of a cost or cash
  line is the field `money`. Two lines of a Kas Bon can have the same name,
  so an entry folds into the last one only where it carries on from it.
  Posting a month's recurring costs is a `created` too.
  `GET /api/v1/history?kind=order|invoice|delivery|kas_bon|bukti_kas&id=…` answers
  `{"entries": [...], "more": bool}`, newest first, 50 at a time
  (`limit` 1–200; `before=<entry id>` for the next page). An order's takes
  in its invoices and deliveries, except `recalculated` (every item change
  brings one per invoice, burying the change itself; they're on the
  invoice's own). Write handlers open their transactions with
  `connectAs(c)`, which carries who's asking into the transaction for
  `record()`; its context is never cancelled, so a save the browser gave up
  on still finishes, as before (`HistoryHandler.go`, tested in
  `HistoryHandler_test.go`). Nothing is pruned: an entry is a few hundred
  bytes. History starts on 20 Dec 2026; earlier changes weren't recorded.
- **Undo keeps payments.** Restoring an order or invoice from the bin relinks
  the Bukti Kas lines that paid its invoices (only lines not since linked to
  something else), so the invoice comes back paid. A record already put
  back answers `404` "There's nothing to put back…".

### Lists that haven't changed aren't sent again

Every successful `GET` under `/api/v1` carries an `ETag` (a hash of the
answer) and `Cache-Control: private, no-cache`. The browser keeps the
answer and asks again with `If-None-Match`; if the answer would be the
same, it gets `304 Not Modified` with no body and uses its copy
(`internal/middleware/etag.go`, after the session check, so only a
signed-in person's answers are tagged). The pages re-ask for whole lists
(orders, items, invoices…) whenever something may have changed, and after
every change anyone saves (see the next section), so most asks find
nothing new. The answer is still built in full to hash it: this
saves the network and the phone, not the server. nginx marks the tag weak
(`W/"…"`) when it compresses an answer; the comparison ignores that.
Errors, empty answers and writes are left alone.

### Others' changes reach every open tab at once

`GET /api/v1/events` is a Server-Sent Events stream; each KMA tab in front
keeps one open (`internal/live`). After every successful write under
`/api/v1` (a POST, PATCH, PUT or DELETE answered below 400, except
`/presence`), every stream gets

```
event: change
data: {"tab":"tab-…","user":7,"tabs":12}
```

the tab that saved it (from the request's `X-Tab` header, so that tab can
skip its own), who, and how many streams are open. It says only that
something changed, never what, so it carries nothing a person couldn't
fetch anyway. `event: presence` is the same for someone opening or leaving
a record or starting or stopping editing (`PresenceHandler.go`). The tabs
then ask again for what they show (mostly answered 304, above), at most
once every 2 seconds, or 40 ms per open tab if that's longer, so all
together they ask about 400 times a second at most however many people
are on. Measured on a private copy: a change is on the other person's
screen in about 0.2 seconds (it was up to a minute); 60 tabs with three
saves a second made about 430 requests a second, 95% answered within 0.01
seconds, at 9% of one core.

- The stream needs a session like everything else, but is registered
  outside the group's ETag middleware, which would hold back an answer
  that never finishes.
- It sends `X-Accel-Buffering: no`, so nginx passes each message on at
  once, and a `: ping` comment every 25 seconds, so a quiet stream outlives
  nginx's 60-second `proxy_read_timeout`. Both were checked through the
  frontend image's own nginx: messages arrive within milliseconds, and a
  quiet stream stays open.
- A stream ends after 5 minutes and the browser opens a new one, which
  checks the session again: someone signed out or deactivated stops
  hearing within 5 minutes (and never heard anything but "something
  changed").
- At most 10 streams per person (429 beyond: one per visible tab; a tab in
  the background closes its own after 30 seconds) and 300 in all (503).
- Publishing never waits: a slow tab keeps up to 16 messages, and newer
  ones are dropped, since it already knows something changed.
- When the server stops (every deploy), `RegisterOnShutdown` ends all the
  streams at once, so stopping still takes a fraction of a second rather
  than waiting the full 20 seconds for them. The browsers reconnect within
  seconds and fetch everything again.
- Nothing is stored; a restart drops the streams and nothing else.

## Auth

This service holds no passwords or sessions. Every route under
`/api/v1` (except `/healthz`) goes through `RequireAuth`
(`internal/middleware/auth.go`), which forwards the caller's session
cookie to a separate **KMA-Auth** service's `/internal/validate`
endpoint over a shared internal network, gated by `AUTH_INTERNAL_KEY`.
Fails closed: if the key isn't configured, or the auth service is
unreachable, or the session doesn't validate, the request is rejected
here — not left to nginx or the frontend to enforce.

A "valid" answer is reused for 15 seconds (keyed by a SHA-256 of the
cookie, at most 1,000 entries), which removes the auth round trip from
most of a page load's API calls. Only reads use it: a write (`POST`,
`PUT`, `PATCH`, `DELETE`) always asks the auth service, so a signed-out,
deactivated or taken-over session can't change anything in those 15
seconds. The trade-off left, agreed with the owner: such a session can
still read for up to 15 seconds. Refusals and auth-service errors are
never reused.

When the remembered answer has run out, the dozen reads of one page load
arrive together; those with the same cookie wait for one check and share
its answer instead of each asking (a load test with 200 people had the
auth service's limit refuse about 3% of reads before this). Writes never
share. The account's name comes along with its id, email and role
(`user_name` on the request), for the presence list.

A write whose browser marks it as coming from another site
(`Sec-Fetch-Site: cross-site` or `same-site`) is refused with `403` "this
request came from another site and was refused", on top of the session
cookie's `SameSite=Lax`. Requests without the header (curl, scripts, older
browsers) are unaffected.

## Running locally

```bash
cp .env.example .env       # set AUTH_INTERNAL_KEY to match KMA-Auth's
go run ./cmd/server        # needs ./db_data/kma.sqlite (auto-created)
                            # and AUTH_INTERNAL_KEY set to match KMA-Auth
go test ./...              # every test; each makes its own throwaway database
```

**Checks on every push.** `.github/workflows/ci.yml` runs on GitHub for
each push to `main` and each pull request: `gofmt` (fails on an
unformatted file), `go vet ./...` and `go test -race ./...`, with the Go
version from `go.mod`. The tests never see the real database: they run in
a temporary folder with their own.

Or via Docker Compose (see below) for the full stack including the
sqlite-db and backup sidecars.

## Deployment topology

Three independent `docker-compose.yaml` stacks (this one, KMA-Auth,
and the frontend) join one external network, `kma_network`, which
**this** stack creates — the other two join it with `external: true`.
nginx fronts everything; the backend's `:8000` is not published to the
host, so the browser only ever reaches this API through nginx, never
directly.

Start them in that order — this one, then KMA-Auth, then KMA-Frontend:

```bash
cd KMA          && docker compose up -d --build
cd ../KMA-Auth  && docker compose up -d --build
cd ../KMA-Frontend && docker compose up -d --build
```

After a code change, update a stack with `./update.sh` instead: it takes
a backup first, then rebuilds and restarts what changed.

**Staying up.** Every container restarts by itself after a crash, but
only while Docker Desktop runs: turn on Docker Desktop's **Settings →
General → Start Docker Desktop when you sign in**, or nothing comes back
after the Mac restarts. (In September the backends sat stopped for over
two weeks before anyone noticed.) A stack stopped with `docker compose
stop` stays stopped until it's started again. On a Linux server Docker
runs as a system service that starts at boot instead (see "Running on a
server of its own" below).

- **Health checks.** The backend is checked every 30s
  (`/api/v1/healthz`); Docker Desktop and `docker compose ps` show it as
  healthy or unhealthy. The backup container shows unhealthy when the
  newest backup is more than 8 days old.
- **Clean stops.** On a stop, restart or update, the backend finishes
  the requests it's working on (up to 20s) before exiting, and closes the
  database properly. It used to be killed mid-request (exit code 2).
- **Logs rotate**: 5 files of 10 MB per container, so they never fill
  the disk. `docker logs kma_backend` shows the backend's.
- **Crashes in someone's browser land here too.** When the app breaks
  in a browser (a page that fails to draw, an error nothing caught), the
  browser posts it to `POST /api/v1/client-error`, and the backend writes
  one line: who, which page, the error, the first lines of where in the
  code, and the browser. Nothing is stored; the log is the record.
  ```bash
  docker logs kma_backend 2>&1 | grep "browser error"
  ```
  Everything in a report comes from the browser, so it's bounded (16 KB
  of JSON; message, stack and page cut short), control characters become
  spaces (no forged log lines), it needs a signed-in session, and each
  person gets 20 reports per 10 minutes; past that it answers 429 and
  later logs how many were dropped. It doesn't count as a change, so
  open tabs aren't told to fetch again (`internal/handler/ClientErrorHandler.go`).
- **The auth service restarting doesn't log anyone out.** The backend
  asks the auth service about every request; when that service is busy
  (rate limiting a burst of requests) or restarting, it retries once and
  then answers 503 "try again", not 401. A 401 sends the browser to the
  login page, so before this, a burst of page loads could sign everyone
  out. Only the auth service saying "this session is invalid" is a 401.

## Running on a server of its own

KMA can move off the Mac onto a server of its own: any computer running
Linux that stays on (Ubuntu or Debian is easiest), in the shop or rented.
The app doesn't change: the same three stacks run in Docker there. The
scripts are in `server/`:

| Script | Runs on | What it does |
|---|---|---|
| `setup.sh` | the server | the first install, fresh or from a bundle (`--replace` swaps out a copy already there); safe to run again |
| `export.sh` | the Mac (or the server, to go back) | packs the data and settings into one file for `setup.sh` |
| `deploy.sh` | the Mac | sends the code to the server and updates it there |
| `update-all.sh` | the server | updates the three stacks in order, each backing up first |
| `health.sh` | the server | says whether each container is up and healthy |
| `kma-watchdog.sh`, `.service`, `.timer` | the server | the watchdog, as a systemd timer |

**What the server needs.** 2 CPU cores, 2 GB of memory (4 GB is easier:
building the app takes most of it for a minute), 20 GB of disk, and SSH.
Intel or ARM both work, since everything is built on the server.
`setup.sh` installs Docker if it's missing (with Docker's own script,
after asking) and makes it start at boot.

**A fresh install**, on the server:

```bash
sudo mkdir -p /opt/kma && sudo chown $USER /opt/kma
git clone https://github.com/DarrenMannuela/KMA.git /opt/kma/KMA
/opt/kma/KMA/server/setup.sh
```

It clones KMA-Auth and KMA-Frontend next to KMA, then asks:

- how staff will open KMA: through Tailscale (recommended, as on the
  Mac), an HTTPS address you set up yourself, or plain http on the shop's
  network only;
- the first admin's email and password (or it makes one up and shows it
  once);
- optionally, the Gmail account that sends invites, and a folder for the
  second copy of the backups.

From the answers it writes the three `.env` files with fresh secrets (the
shared `AUTH_INTERNAL_KEY`, the two-factor key), starts KMA, KMA-Auth and
KMA-Frontend in that order, waiting for each to be healthy, signs the
Tailscale container in (it shows a link to approve) and installs the
watchdog. Every answer can come from the environment instead (`KMA_URL`,
`KMA_ADMIN_EMAIL` and the rest, listed at the top of `setup.sh`).

**Moving from the Mac** keeps the address,
`https://kma.corvus-grouper.ts.net`, so installed apps, bookmarks and
every account, password and two-factor code carry on.

**A practice run first.** KMA keeps running on the Mac, and nobody
notices: on the Mac, `./server/deploy.sh you@server`, then
`./server/export.sh` (no `--final`), copy the bundle over and run
`setup.sh` with it on the server. The server builds everything (the slow
part, 10 to 20 minutes the first time) and runs a copy of the data under
the Tailscale name `kma-1`, as the Mac still has `kma`. Sign-in only works
at the real address, so the copy isn't used. Run it as often as you like;
moving day then takes about 10 minutes.

**Moving day**, after hours, as staff are offline meanwhile:

1. Send the newest code: `./server/deploy.sh you@server` on the Mac.
2. On the Mac: `./server/export.sh --final`. It stops the backend, the
   auth service and the Mac's watchdog (`launchctl unload -w`, so it stays
   off after a restart too), takes fresh backups, and packs the database,
   the photos, the accounts and the two `.env` files into
   `kma-move-<date>.tar` next to the three folders. `KMA_YES=1` skips its
   question.
3. Free the Tailscale name: on the Mac, `tailscale serve --https=443 off`
   and `tailscale set --hostname=kma-old-mac`. If the name was set in the
   admin console, that wins: there, **Machines → kma → ⋯ → Edit machine
   name**.
4. `scp ../kma-move-<date>.tar you@server:`, then on the server:
   `/opt/kma/KMA/server/setup.sh --replace ~/kma-move-<date>.tar`
   (`--replace` only when the server already has a copy, such as the
   practice run's). It checks both databases first (SQLite's integrity
   check) and changes nothing if either fails. Then it puts the database,
   the photos and the accounts in place with the Mac's settings: the same
   keys, so sessions and two-factor codes still work. Whatever the server
   had is set aside as `before-setup-<date>` (the databases and photos in
   `db_data/` and `auth_db_data/`, the settings as
   `.env.before-setup-<date>`), never deleted. Its own backup folder is
   kept. Last, it asks Tailscale for the name `kma` again, now that the
   Mac let go of it. If the name is still taken, setup says so and how to
   fix it.
5. Open the address, sign in, and open an order with photos.
6. On the Mac, `docker compose down` in KMA-Frontend, KMA-Auth and KMA
   (only the containers go; the data stays in the folders, as one more
   copy), and delete the bundle from both computers: it holds the secrets
   and the accounts' password hashes.

What `setup.sh` does with a bundle, in short:

- **The server has no data yet** (nothing entered, or nothing there):
  the bundle's data, accounts and settings go in.
- **The server holds records**: nothing is replaced without `--replace`,
  which asks first. Restoring a backup is `backup/restore.sh`'s job.
- **The data, the accounts and the settings move together**, never one
  on its own: the accounts need the settings' keys, as two-factor secrets
  are encrypted with `AUTH_TOTP_ENCRYPTION_KEY`.

While it works, the watchdog leaves the server alone.

**Going back**, if the server isn't working out:

1. On the server: `KMA/server/export.sh --final`. That packs what was
   entered there, and stops its backend, auth service and watchdog.
2. Copy that bundle to the Mac.
3. On the server, rename its Tailscale device and stop it:
   `docker exec kma_tailscale tailscale --socket=/tmp/tailscaled.sock set --hostname=kma-server-off`,
   then `docker compose --profile tailscale down` in KMA-Frontend.
4. On the Mac:
   - `docker compose up -d` in KMA, KMA-Auth and KMA-Frontend;
   - restore the bundle's `kma.sqlite.gz` and `auth.sqlite.gz` with each
     stack's `backup/restore.sh`, and unpack `kma-uploads.tar.gz` into
     `KMA/uploads`;
   - `tailscale set --hostname=kma`, `tailscale serve --bg 8088`, and
     `launchctl load -w ~/Library/LaunchAgents/com.kma.watchdog.plist`.

**Double-click scripts.** The steps above, from the practice run to
going back, also come as `.command` files you double-click on the Mac.
They're kept outside the repositories, in a folder on the Mac's Desktop
(KMA Server Setup), next to a guide and a buying list. They only call
these scripts, so they don't go out of date when the code changes.

**Tested** on 24 Dec 2026, never with the live data:

- **On a throwaway Linux machine** (Docker 29 inside Docker, with a copy
  of the demo data):
  - a fresh install;
  - a move with `export.sh --final` and the bundle. Every client, order,
    invoice and delivery came across, with the photos and the accounts,
    and the old password still signed in;
  - a start by hand before setup had run;
  - running setup again;
  - the watchdog with one stack stopped, with everything down, and while
    paused;
  - `update-all.sh` and `check.sh`.
- **With the double-click scripts, over SSH to a pretend server** (with
  a stand-in for `docker`, and on the Mac for `docker`, `tailscale` and
  `launchctl`):
  - the practice run twice: the second set the first copy aside;
  - an update: a new file arrived, a deleted one went, ignored files and
    the server's data and settings stayed;
  - the check;
  - the move;
  - going back: a client and a photo added on the server came back to
    the Mac.
- **Settings**:
  - a server set up on its own and then given the bundle took the
    bundle's keys, kept its backup folder and switched to Tailscale;
  - a server holding records kept its own settings;
  - answering no to `--replace` changed nothing.

The Tailscale branch and Debian's apt step were tested with a stand-in for
`docker`, and the systemd units passed `systemd-analyze verify`. Not yet
on a real server, nor with a real Tailscale sign-in.

**Updates after the move.** Test on the Mac as now, then run
`./server/deploy.sh you@server`. It copies the code (never the data, the
`.env` files, `node_modules` or `.git`; whatever `.gitignore` leaves out
stays out; uncommitted changes go too) and runs `update-all.sh` there,
which updates KMA, KMA-Auth and KMA-Frontend in order, each taking a
backup first, removes the images the rebuild replaced, and ends with
`health.sh`. Or commit, push, and on the server run
`KMA/server/update-all.sh --pull`. Pick one way and keep to it:
`deploy.sh` overwrites the server's files with the Mac's, so mixing the
two leaves git on the server with changes it didn't expect.

**Day to day on the server:**

```bash
/opt/kma/KMA/server/health.sh             # is everything up?
journalctl -u kma-watchdog                # did the watchdog have to start anything?
docker logs kma_backend --since 1h        # the backend's log
sudo /opt/kma/KMA/backup/check.sh         # practise a restore (sudo: the containers own the files)
```

**Who can reach it.**

- **Tailscale** (`https://<name>.<tailnet>.ts.net`): nginx listens on
  `127.0.0.1:8088` only, and KMA's Tailscale container (KMA-Frontend's
  README, "Tailscale in its own container") passes the tailnet's HTTPS
  address to it. Nothing is open to the internet or the shop's network.
  Keep the server's firewall closed except SSH (Ubuntu:
  `sudo ufw allow OpenSSH && sudo ufw enable`).
- **Your own HTTPS address**: nginx listens on `127.0.0.1:8088`, and a
  proxy you run (Caddy, a Cloudflare tunnel) passes the address to it.
  `setup.sh` sets the auth service's allowed origin and cookie domain from
  the address.
- **Plain http on the shop's network**: port 80 on every network the
  server is on. The auth service then runs in development mode, because
  browsers don't keep the Secure cookies production asks for over plain
  http. Browsers mark it "Not secure", and the app can't be installed
  from it.

**Backups on the server** are the same containers, daily (`setup.sh`
sets `BACKUP_EVERY_DAYS=1`, as on the Mac). There's no iCloud there, so
the second copy (`BACKUP_COPY_DIR`, see Backups below) goes to an
external drive mounted on the server, or to a folder that rclone copies
to Google Drive:

```bash
sudo apt install rclone && rclone config     # once: add Google Drive, named gdrive
crontab -e                                   # then add:
# 30 * * * * rclone copy /mnt/kma-backups gdrive:KMA-Backups
```

The auth backups hold every account's password hash: keep that Drive
folder to yourself. `setup.sh` clears a `BACKUP_COPY_DIR` that came from
the Mac (the iCloud path doesn't exist on the server) and asks for a new
one.

**The watchdog** checks the app on the server itself every 5 minutes
(`http://127.0.0.1:8088`, not the Tailscale address). It starts Docker
if it isn't running, starts any stack that doesn't answer, and restarts
the Tailscale container when it's unhealthy, then checks again and says
whether that worked (once per problem; see Watchdog below). It leaves
everything alone while `setup.sh`, `update-all.sh`, an `update.sh` or a
`restore.sh` works: they put a `.kma-maintenance` file next to the three
folders (ignored after an hour, should one be left behind). To pause it
by hand: `sudo systemctl stop kma-watchdog.timer` (and `start` to resume).
To get its messages on a phone, `sudo systemctl edit kma-watchdog`, add
`[Service]` and `Environment=KMA_ALERT_URL=https://ntfy.sh/<a-long-random-name>`
underneath, and subscribe to that name in the ntfy app.

## Backups

The `backup` container backs up the database **and the client-item
photos** into `./backups/` every 7 days:

- `kma-<date>.sqlite.gz`: a live, WAL-safe `sqlite3 .backup` snapshot of
  `kma.sqlite`, which must pass SQLite's integrity check before it
  counts. One that fails is kept as `…_FAILED-CHECK.bad`, nothing is
  pruned, and the failure shows in `docker logs kma_backup`.
- `kma-uploads-<date>.tar.gz`: the `uploads/` folder.
- The newest 8 of each are kept: pruned by count, never by age, so a
  stack that was down for a month still has its last 8 backups when it
  comes back.

**When.** Cron checks every hour and takes a backup when the newest is
`BACKUP_EVERY_DAYS` old or more (default 7), and it also checks when the
container starts. A fixed weekly time (it used to be Sunday 2 AM UTC) is
missed whenever the Mac is asleep or off then; this way the week's
backup is taken within the hour of the Mac being on. Times are Jakarta
time. Change the number kept with `BACKUP_KEEP` in `docker-compose.yaml`;
change how often with `BACKUP_EVERY_DAYS` in `.env` (daily, for example,
caps how much a restore could lose):

```bash
echo "BACKUP_EVERY_DAYS=1" >> .env
docker compose up -d --force-recreate backup
```

**A second copy.** The backups sit on the same disk as the database, so
a failed disk (or a lost or stolen Mac) takes both. Set `BACKUP_COPY_DIR`
in `.env` to an external drive or a synced folder (iCloud Drive, Google
Drive) and every backup is copied there too. The copy keeps the newest
30 database backups (`BACKUP_COPY_KEEP`; they're about 45 KB each, so a
month of daily ones reaches back past a mistake nobody noticed for a
while) and the same 8 photo backups as `./backups/`.

On this Mac it's iCloud Drive, since 22 Dec 2026: `BACKUP_COPY_DIR=<home>/Library/Mobile Documents/com~apple~CloudDocs/KMA-Backups/kma`
(no quotes, though the path has a space; the auth stack's goes to
`…/KMA-Backups/kma-auth`). Finder shows it as **iCloud Drive →
KMA-Backups**, and so does icloud.com, from any computer. Before that it was
`~/Desktop/KMA-Backups`, on the same disk; that folder is no longer
updated and can be deleted. Docker Desktop could write there without a
prompt; if it ever can't, `docker logs kma_backup` shows the `cp` error
and the backup in `./backups/` is still taken.

Setting one up:

```bash
copy="$HOME/Library/Mobile Documents/com~apple~CloudDocs/KMA-Backups/kma"   # or an external drive
mkdir -p "$copy"
echo "BACKUP_COPY_DIR=$copy" >> .env
docker compose up -d --force-recreate backup
docker exec kma_backup sh /backup.sh   # take one now and confirm it copied
./backup/check.sh                      # "Second copy  same file, in …"
```

Using Google Drive instead of a plain folder: install **Google Drive for
desktop**, sign in, and in its settings pick **"Mirror files"** for the
folder you'll use (not "Stream files" — a streamed file isn't always
actually present on disk, which a Docker bind mount needs). Then point
`BACKUP_COPY_DIR` at the mirrored path, typically
`~/Library/CloudStorage/GoogleDrive-<your-email>/My Drive/KMA-Backups/kma`
(the exact path only exists once the app's installed and signed in —
check `ls ~/Library/CloudStorage/` to confirm it before using it).

```bash
docker exec kma_backup sh /backup.sh                    # take a backup now
docker logs kma_backup                                  # when backups ran
./backup/restore.sh backups/kma-<date>.sqlite.gz        # put one back
tar -xzf backups/kma-uploads-<date>.tar.gz -C uploads   # and its photos
```

**Practise a restore** (nothing live is touched), every month or so and
after changing where backups go:

```bash
./backup/check.sh                                              # newest KMA backup
./backup/check.sh backups/kma-<date>.sqlite.gz                 # a given one
./backup/check.sh ../KMA-Auth/auth_backups/auth-<date>.sqlite.gz   # the accounts
```

It unpacks the backup into a temporary folder and checks that copy:
SQLite's integrity and foreign-key checks, then every table's row count
next to the live database's (opened read-only; a few more rows live is
normal, the live one has moved on). It checks the second copy
(`BACKUP_COPY_DIR`) is the same file byte for byte, and that the photos
backup from the same run unpacks. It ends "This backup can be restored." or
says what's wrong and exits 1. Practised on 20 Dec 2026: the newest KMA
and auth backups passed, the second copies matched, and the backend
started on a restored copy, added its new tables, and served all its
orders, invoices, deliveries, clients and items.

`restore.sh` checks the backup first, asks you to type `yes`, stops the
backend, moves the current database (with its `-wal`/`-shm` files) to
`db_data/before-restore-<date>/` so the restore can itself be undone,
and starts the backend again.

Things preserved in that container's setup, in case they regress:
- `init: true` is load-bearing, not cosmetic — busybox `crond` needs a
  real PID 1 to own process groups, and without it the container
  crash-loops instead of running on schedule (see the comment in
  `docker-compose.yaml`).
- Cron starts jobs with an empty environment, so the container saves its
  settings to `/run/backup.env` when it starts and `backup.sh` reads them
  back. Without that, the scheduled run in the auth stack looked for the
  wrong file.
- The database folder is mounted read-write, though the backup only
  reads: after the backend stops cleanly SQLite has removed its
  `-wal`/`-shm` files, and opening the database then has to create them.
  Read-only, no backup could be taken while the backend was down.
- `sqlite3`, `dcron` and `tzdata` are built into the image
  (`backup/Dockerfile`) instead of installed at every start, which needed
  the internet: booting without a connection left the container
  crash-looping with no backups.
- An empty database file counts as "nothing to back up yet". On a fresh
  install the backup container starts while the database is still the
  empty file the sqlite container made, and that used to be logged as a
  failed backup and kept as a `.bad` file (found setting up a server, 24
  Dec 2026).

## Yearly files

**What.** When a year is over, its records are written to a folder of
their own, `arsip/<year>/`: one file per kind of record, as Excel and as
CSV, and a copy of the whole database. Every name says its year, so a file
sent to the bookkeeper still says what it is:

```
arsip/2026/Excel/KMA-2026-Pesanan.xlsx       orders
                 KMA-2026-Isi-Pesanan.xlsx   their items
                 KMA-2026-Invoice.xlsx
                 KMA-2026-Pengiriman.xlsx    DO and Surat Jalan, a row per line
                 KMA-2026-Produksi.xlsx      Kas Bon lines: materials
                 KMA-2026-Operasional.xlsx   Kas Bon lines: running costs
                 KMA-2026-Bukti-Kas.xlsx     cash received
                 KMA-2026-Penawaran.xlsx     quotations
arsip/2026/CSV/KMA-2026-….csv                the same eight
arsip/2026/KMA-2026-Database.sqlite          everything, as it was then
```

In Excel the dates and amounts are real ones (they sort, filter and add
up), and Invoice, Produksi, Operasional and Bukti Kas end in a total. A
cancelled invoice is listed as "Batal" with nothing asked for, so that
total is what the app's Keuangan page shows as Ditagihkan.

**How.** Nothing to do: the server makes them in the first hour of the new
year, or when it's next on. Open the folder in Finder, or in iCloud Drive
→ KMA-Backups → kma → arsip, where the backup puts a second copy once a
day. Work on a copy of a file: the ones in the folder can be replaced.

- **January.** December's Kas Bons and payments are often entered late, so
  through January last year's files are made again on a day after something
  in them changed. From 1 February they stay as they are. To have them made
  once more, delete the year's folder and restart the backend
  (`docker compose restart backend`).
- **Which year.** The record's own date, as the day it is in Jakarta: a day
  is stored as the moment it starts there, so 1 January 2027 reads
  `2026-12-31 17:00` in the database. An item goes with its order.
- **They outlast a lost database.** If the database suddenly has less than
  half of a year's lines, its files are left alone and the log says so.
- **The live database keeps every year.** Nothing is moved out of it: an
  unpaid invoice or an unfinished order carries on into the new year, and
  the app shows any year with the switch on its lists. The yearly database
  is there to look back at, and the sqlite container has the folder mounted
  read-only for that:

  ```bash
  docker exec -it kma_sqlite_server sqlite3 -readonly /arsip/2026/KMA-2026-Database.sqlite
  ```
- **Private.** They hold clients' names, addresses and prices, so git and
  the image build leave the folder out, and `server/deploy.sh` never sends
  it. Moving to another server: that server makes its own from the moved
  database; copy `arsip/` over by hand to keep the old ones exactly.

Code: `internal/handler/YearFiles.go` (what goes in, and when) and
`xlsx.go` (the Excel files).

## Watchdog

On 2026-10-14 the `kma_backend` and `kma_auth_backend` containers stopped
cleanly (not a crash) while the Mac stayed up the whole time — Docker
Desktop itself most likely restarted (e.g. an auto-update) without bringing
the containers back, despite `restart: unless-stopped` being set everywhere.
Nobody noticed: the app was just unreachable for about 41 hours until it
came up in unrelated testing.

`watchdog/kma-watchdog.sh` is the fix. It runs every 5 minutes via a macOS
LaunchAgent (`watchdog/com.kma.watchdog.plist`), so an outage like that
self-heals within 5 minutes instead of going unnoticed for days. Each run,
in order:

1. **Docker Desktop.** If it isn't running, the watchdog opens it and waits
   up to 3 minutes. The containers then start by themselves.
2. **The stacks**, asked on this Mac directly (`http://127.0.0.1:8088`).
   It takes a second look 30 seconds later first, as things answer late
   just after the Mac wakes. Then:
   - when the backend or the auth service doesn't answer, it runs
     `docker compose up -d` in that repo;
   - when nginx doesn't answer, it runs it in all three, KMA first.
3. **The address staff use** (`https://kma.corvus-grouper.ts.net`). When
   KMA answers on the Mac but not there, it's the way in: if Tailscale
   isn't connected, the watchdog opens it.

**What it tells you.** One notification per problem, sent only after it
has checked whether its fix worked:

- fixed: "KMA's backend had stopped. Started it again, and it works.";
- not fixed: "…didn't come back after being started", "Docker Desktop
  isn't running and didn't start", "…doesn't answer. Is Tailscale
  connected?";
- once a problem it couldn't fix is over: "KMA is working again."

The same notification comes again only after an hour.

Docker Desktop starting in the first 15 minutes after the Mac starts is
expected, so that's logged without a notification. Docker failing to
start is still notified.

The watchdog leaves everything alone while a `.kma-maintenance` file
younger than an hour sits in `~/Documents/vscode`. `update.sh` (both
stacks), `restore.sh`, `setup.sh` and `update-all.sh` make one while they
work, so a rebuild isn't reported as an outage. The log keeps its last
2,000 lines once it passes 1 MB.

**Until 25 Dec 2026** it notified "KMA backend was down — restarted it"
for each stack, every 5 minutes, without checking. When Docker Desktop
wasn't running (it didn't open by itself after the Mac restarted),
nothing could restart, yet the notifications kept coming. That accounted
for nearly all of its 6,000 log entries since October: for example, 40
minutes of them after the restart at 13:39 on 25 Dec, when the app came
back only once Docker Desktop was opened at 14:19. Turning on Docker
Desktop's **Settings → General → Start Docker Desktop when you sign in**
avoids the wait. Without it, the watchdog now opens Docker Desktop itself
at sign-in.

**Setup on a given Mac** (this has to be redone per machine — it's local
background automation, not something `docker compose up` brings with it):

```bash
# The script can't run from inside this repo (or anywhere under
# ~/Documents) — macOS blocks background processes from executing files
# there even with correct permissions. ~/Library/Scripts isn't protected.
mkdir -p ~/Library/Scripts
cp watchdog/kma-watchdog.sh ~/Library/Scripts/kma-watchdog.sh
chmod +x ~/Library/Scripts/kma-watchdog.sh

# The plist hardcodes an absolute path to that script and to this user's
# home — edit watchdog/com.kma.watchdog.plist first if the username or
# the script's install path above differs from /Users/darrenmp/...
cp watchdog/com.kma.watchdog.plist ~/Library/LaunchAgents/com.kma.watchdog.plist
launchctl load ~/Library/LaunchAgents/com.kma.watchdog.plist
```

**Checking it:**

```bash
launchctl list | grep kma           # loaded, and its last exit code (0 = OK)
cat ~/Library/Logs/kma-watchdog.log      # only has entries when something was wrong
cat ~/Library/Logs/kma-watchdog.state    # the last problem it notified about, if any
cat ~/Library/Logs/kma-watchdog.err.log  # should be empty
```

**After editing the script**, re-copy it and kickstart a fresh run (editing
the file in place doesn't change what launchd already loaded):

```bash
cp watchdog/kma-watchdog.sh ~/Library/Scripts/kma-watchdog.sh
launchctl kickstart -k gui/$(id -u)/com.kma.watchdog
```

**On a server of its own**, `server/kma-watchdog.sh` does the same job
as a systemd timer, and `setup.sh` installs it (see "Running on a server
of its own"). It checks the same way and says what happened in the
journal (`journalctl -u kma-watchdog`). Its message on a phone
(`KMA_ALERT_URL`) also comes once per problem. When Docker isn't
running, it starts it with `systemctl start docker`. After a move the Mac's LaunchAgent has to go, or it would
start the Mac's old copy again whenever the address doesn't answer:
`export.sh --final` unloads it with `-w`, so it stays off after a restart
too. Keep the file: going back loads it again. On the server,
`export.sh --final` stops its timer the same way, for a move back.

## Photos

Client-item photos are saved to `uploads/client-items/` in this folder
(mounted into the backend at `/app/uploads`), and backed up with the
database. So are the bordir and sablon designs (`supplier-designs/`), the
suppliers' files (`supplier-documents/`) and the photos of signed deliveries
(`delivery-photos/`). Until October 2026 they were saved inside the backend
container only, where any rebuild would have deleted them.

## On a phone

The frontend is served to the tailnet over HTTPS by `tailscale serve`
(at `https://<mac-name>.<tailnet>.ts.net`), and can be installed as an
app from there: Chrome's menu → **Install app** on Android, Safari's
Share → **Add to Home Screen** on an iPhone. See KMA-Frontend's README.
It's reachable while the Mac is awake and Tailscale and Docker Desktop
are running.

## Security notes

- **This repository is public.** Everything committed can be read by
  anyone, including its history. `.gitignore` keeps out the database,
  backups, photos, `.env` files, keys and certificates; check `git
  status` before every commit all the same.
- If `.env` or the database is ever committed by mistake, deleting it
  in a later commit isn't enough: it stays in the history. Rotate the
  key it held (KMA-Auth's `AuthRotate.md`) and treat its data as public.
- `.dockerignore` keeps the database, backups, photos and `.env` out of
  image builds (they used to be sent to Docker, and kept in its build
  cache, on every build).
- **Ids from the URL are values, never SQL.** Every lookup by id is
  `Where("id = ?", id)`. GORM's shorthand `db.First(&x, id)` treats a
  non-numeric string as raw SQL, so `/client/999 OR 1=1` used to return a
  client, and the same in a supplier delete could have deleted them all.
  Keep to the `?` form (`internal/handler/safety_test.go` checks it).
- **A catalogue item can't name its own photo file.** `photo_path` is set
  only by the photo upload, and deleting a photo only ever touches files in
  `uploads/client-items/`. Taken from a request, it used to let deleting an
  item delete any file the server could reach, the database included.
- Dependencies are checked with
  `GOTOOLCHAIN=go1.25.14 go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...`
  (clean as of October 2026). The project builds with Go 1.25, so pin
  library versions that still support it (`golang.org/x/text` v0.42+ needs
  Go 1.26).
