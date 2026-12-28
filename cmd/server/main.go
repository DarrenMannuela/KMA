package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/DarrenMannuela/KMA/internal/database"
	"github.com/DarrenMannuela/KMA/internal/handler"
	"github.com/DarrenMannuela/KMA/internal/live"
	mw "github.com/DarrenMannuela/KMA/internal/middleware"
	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

func main() {
	err := database.AutoMigrate()
	if err != nil {
		// If DB fails, we stop the server immediately
		log.Fatalf("Failed to connect to database: %v", err)
	}

	// Open the shared connection now, so a database that can't be opened stops
	// the server at start rather than mid-request.
	handler.Connect()
	log.Printf("SQLite %s", handler.SQLiteVersion())
	// Table statistics for the query planner, now and every few hours.
	handler.Optimize(true)
	stopOptimizing := make(chan struct{})
	go handler.KeepOptimized(stopOptimizing)
	// Photos of deliveries deleted too long ago to put back.
	go handler.SweepDeliveryPhotos()

	r := gin.Default()
	// The largest thing anyone sends is a 20MB catalogue PDF (nginx allows
	// 25MB); anything bigger is refused before it's read into memory.
	r.Use(func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 25<<20)
		c.Next()
	})

	// The OpenAPI spec, for the Swagger UI below.
	r.StaticFile("/docs/kma.yaml", "api/kma.yaml")

	// Catalogue photos (written by UploadClientItemPhoto), behind RequireAuth
	// like the API: they're client-confidential.
	uploads := r.Group("/uploads")
	uploads.Use(mw.RequireAuth())
	// A photo's address carries ?v=<when it was uploaded>, and a new upload
	// gets a new one, so a browser can keep each for good instead of asking
	// again on every catalogue view. private: never in a shared cache.
	uploads.Use(func(c *gin.Context) {
		if c.Query("v") != "" {
			c.Header("Cache-Control", "private, max-age=31536000, immutable")
		}
		c.Next()
	})
	uploads.Static("/", "./uploads")

	// 2. Swagger UI Route
	// This points the browser UI to the YAML file served above
	url := ginSwagger.URL("http://localhost:8000/docs/kma.yaml")
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, url))

	// Outside the auth group: "is the backend up", whether or not the caller
	// is logged in. Also pings the database — the watchdog polls exactly this
	// endpoint to decide whether to restart anything, so a healthy process
	// sitting on a locked/corrupted/unreachable database needs to report
	// unhealthy too, not just "the process is running".
	r.GET("/api/v1/healthz", func(c *gin.Context) {
		sqlDB, err := handler.Connect().DB()
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"ok": false, "error": "database unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := sqlDB.PingContext(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"ok": false, "error": "database unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// RequireAuth is the security boundary: every request's session is checked
	// with the auth service before it reaches a handler.
	v1 := r.Group("/api/v1")
	v1.Use(mw.RequireAuth())
	// After the session check, so only a signed-in person's answers are
	// tagged: a list that hasn't changed since the browser last had it is
	// answered 304 with no body (see middleware/etag.go).
	v1.Use(mw.ETag())
	// After every saved change, every open tab hears "something changed" and
	// fetches what it shows again (see internal/live). Presence reports are
	// about where people are, not changes; they announce themselves. Crash
	// reports change nothing anyone sees.
	v1.Use(live.AnnounceChanges("/api/v1/presence", "/api/v1/client-error"))
	{
		// Order Entry
		v1.GET("/order", handler.GetOrders)
		v1.GET("/order/*id", handler.GetOrderByID)
		v1.POST("/order", handler.PostOrders)
		v1.PATCH("/order/*id", handler.UpdateOrders)
		v1.DELETE("/order/*id", handler.DeleteOrders)

		// Delivery Entry
		v1.GET("/delivery", handler.GetDelivery)
		v1.GET("/delivery/*id", handler.GetDeliveryByID)
		v1.POST("/delivery", handler.PostDelivery)
		v1.PATCH("/delivery/*id", handler.UpdateDelivery)
		v1.DELETE("/delivery/*id", handler.DeleteDelivery)

		// Photos of a delivery: the signed DO or Surat Jalan (see
		// DeliveryPhotoHandler.go).
		v1.GET("/delivery-photo", handler.GetDeliveryPhotos)
		v1.POST("/delivery-photo", handler.UploadDeliveryPhoto)
		v1.DELETE("/delivery-photo/:id", handler.DeleteDeliveryPhoto)

		// Quotations (Surat Penawaran Harga). One becomes an order through
		// POST /order with its quotation_id.
		v1.GET("/quotation", handler.GetQuotations)
		v1.GET("/quotation/*id", handler.GetQuotationByID)
		v1.POST("/quotation", handler.PostQuotation)
		v1.PATCH("/quotation/*id", handler.UpdateQuotation)
		v1.DELETE("/quotation/*id", handler.DeleteQuotation)

		// Supplier Entry
		v1.GET("/supplier", handler.GetSupplier)
		v1.POST("/supplier", handler.PostSupplier)
		v1.GET("/supplier/*id", handler.GetSupplierByID)
		v1.PATCH("/supplier/*id", handler.UpdateSupplier)
		v1.DELETE("/supplier/*id", handler.DeleteSupplier)

		// Supplier catalogue — materials and, per material, colour swatches.
		// Database-backed counterpart to the frontend's hard-coded SAI
		// catalogue (src/data/saiCatalogue.ts): any other supplier's
		// materials/colours/prices are entered here instead of shipped in
		// a release.
		v1.GET("/supplier-material", handler.GetSupplierMaterials)
		v1.GET("/supplier-material/by-supplier", handler.GetSupplierMaterialsBySupplier)
		v1.GET("/supplier-material/:id", handler.GetSupplierMaterialByID)
		v1.POST("/supplier-material", handler.PostSupplierMaterial)
		v1.PATCH("/supplier-material/:id", handler.UpdateSupplierMaterial)
		v1.DELETE("/supplier-material/:id", handler.DeleteSupplierMaterial)

		v1.GET("/supplier-material-color", handler.GetSupplierMaterialColors)
		v1.GET("/supplier-material-color/by-material", handler.GetSupplierMaterialColorsByMaterial)
		v1.GET("/supplier-material-color/grouped", handler.GetSupplierMaterialColorsGrouped)
		v1.POST("/supplier-material-color", handler.PostSupplierMaterialColor)
		v1.PATCH("/supplier-material-color/:id", handler.UpdateSupplierMaterialColor)
		v1.DELETE("/supplier-material-color/:id", handler.DeleteSupplierMaterialColor)

		// Supplier documents — the catalogue/price-list PDFs themselves, as
		// opposed to the structured materials/colours above. A supplier can
		// have several (POST adds, it never replaces), served back through
		// the same /uploads static route as client-item photos.
		// A bordir/sablon supplier's designs (logos, slogans) with their photos.
		// An invoice's sheet layout and formatting (widths, folds, bold, fills…), shared by everyone.
		v1.GET("/invoice-sheet", handler.GetInvoiceSheet)
		v1.PUT("/invoice-sheet", handler.PutInvoiceSheet)
		// Who has which invoice, delivery or order open (in memory; see PresenceHandler.go).
		v1.POST("/presence", handler.PostPresence)
		// A crash in someone's browser, written to this server's log (see ClientErrorHandler.go).
		v1.POST("/client-error", handler.PostClientError)
		// Who changed what on an order, invoice or delivery (see HistoryHandler.go).
		v1.GET("/history", handler.GetHistory)
		// The live-updates stream (internal/live) is registered below the
		// group: it needs the session check but not ETag, which holds a GET's
		// answer until it's finished, and this one never is.
		// Print layouts: one per document (invoice, kwitansi, sj, do, spk, sph), shared by everyone.
		v1.GET("/print-layout", handler.GetPrintLayouts)
		v1.PUT("/print-layout/:type", handler.PutPrintLayout)
		v1.DELETE("/print-layout/:type", handler.DeletePrintLayout)
		v1.GET("/supplier-design", handler.GetSupplierDesigns)
		v1.GET("/supplier-design/by-supplier", handler.GetSupplierDesignsBySupplier)
		v1.POST("/supplier-design", handler.PostSupplierDesign)
		v1.PATCH("/supplier-design/:id", handler.UpdateSupplierDesign)
		v1.DELETE("/supplier-design/:id", handler.DeleteSupplierDesign)
		v1.POST("/supplier-design/:id/photo", handler.UploadSupplierDesignPhoto)
		v1.DELETE("/supplier-design/:id/photo", handler.DeleteSupplierDesignPhoto)

		v1.GET("/supplier-document/by-supplier", handler.GetSupplierDocumentsBySupplier)
		v1.POST("/supplier/:id/document", handler.UploadSupplierDocument)
		v1.DELETE("/supplier-document/:id", handler.DeleteSupplierDocument)

		// Undo for a deleted order, invoice, delivery, client or supplier: the
		// delete's 204 carries X-Restore-Id; this puts it all back.
		v1.POST("/trash/:id/restore", handler.RestoreDeleted)

		// Finance Header Entry — shared parent for Production and Operation
		// Kas Bons. Filter by type with ?type=production or ?type=operation.
		v1.GET("/finance-header", handler.GetFinanceHeaders)
		v1.GET("/finance-header/*id", handler.GetFinanceHeaderByID)
		v1.POST("/finance-header", handler.PostFinanceHeader)
		v1.PATCH("/finance-header/*id", handler.UpdateFinanceHeader)
		v1.DELETE("/finance-header/*id", handler.DeleteFinanceHeader)

		// Production Item Entry — material lines under a production header
		v1.GET("/production-item", handler.GetProductionItems)
		v1.GET("/production-item/by-header", handler.GetProductionItemsByHeader)
		v1.GET("/production-item/grouped", handler.GetProductionItemsGrouped)
		v1.POST("/production-item", handler.PostProductionItem)
		v1.PATCH("/production-item/:id", handler.UpdateProductionItem)
		v1.DELETE("/production-item/:id", handler.DeleteProductionItem)

		// Operation Item Entry — cost lines under an operation header
		v1.GET("/operation-item", handler.GetOperationItems)
		v1.GET("/operation-item/by-header", handler.GetOperationItemsByHeader)
		v1.GET("/operation-item/grouped", handler.GetOperationItemsGrouped)
		v1.POST("/operation-item", handler.PostOperationItem)
		v1.PATCH("/operation-item/:id", handler.UpdateOperationItem)
		v1.DELETE("/operation-item/:id", handler.DeleteOperationItem)

		// Bukti Kas Header Entry — cash RECEIVED, separate from the Kas
		// Bon headers above (which record cash going out).
		v1.GET("/bukti-kas-header", handler.GetBuktiKasHeaders)
		v1.GET("/bukti-kas-header/*id", handler.GetBuktiKasHeaderByID)
		v1.POST("/bukti-kas-header", handler.PostBuktiKasHeader)
		v1.PATCH("/bukti-kas-header/*id", handler.UpdateBuktiKasHeader)
		v1.DELETE("/bukti-kas-header/*id", handler.DeleteBuktiKasHeader)

		// Bukti Kas Item Entry — cash-received lines under a Bukti Kas header
		v1.GET("/bukti-kas-item", handler.GetBuktiKasItems)
		v1.GET("/bukti-kas-item/by-header", handler.GetBuktiKasItemsByHeader)
		v1.GET("/bukti-kas-item/grouped", handler.GetBuktiKasItemsGrouped)
		v1.POST("/bukti-kas-item", handler.PostBuktiKasItem)
		v1.PATCH("/bukti-kas-item/:id", handler.UpdateBuktiKasItem)
		v1.DELETE("/bukti-kas-item/:id", handler.DeleteBuktiKasItem)

		// Kas Bon changes in one transaction (new Kas Bon, paste, import,
		// bulk edit, undo), monthly budgets and recurring costs. Each call
		// can touch up to ~2000 rows including deletes, so these three
		// carry a per-user rate limit the rest of v1 doesn't need.
		v1.POST("/finance/batch", mw.RateLimitBatch(), handler.PostFinanceBatch)
		v1.POST("/bukti-kas/batch", mw.RateLimitBatch(), handler.PostBuktiKasBatch)
		v1.POST("/client-catalogue/batch", mw.RateLimitBatch(), handler.PostCatalogueBatch)
		v1.GET("/budget", handler.GetBudgets)
		v1.PUT("/budget", handler.PutBudget)
		v1.GET("/recurring-cost", handler.GetRecurringCosts)
		v1.POST("/recurring-cost", handler.PostRecurringCost)
		v1.POST("/recurring-cost/post-month", handler.PostRecurringMonth)
		v1.PATCH("/recurring-cost/:id", handler.UpdateRecurringCost)
		v1.DELETE("/recurring-cost/:id", handler.DeleteRecurringCost)

		// Order-Recap Entry
		v1.GET("/invoice", handler.GetInvoice)
		v1.GET("/invoice/*id", handler.GetInvoiceByID)
		v1.POST("/invoice", handler.PostInvoice)
		v1.PATCH("/invoice/*id", handler.UpdateInvoice)
		v1.DELETE("/invoice/*id", handler.DeleteInvoice)

		// Item Entry
		v1.GET("/item", handler.GetItems)
		v1.GET("/item/by-order", handler.GetItemsByOrder)
		v1.GET("/item/:id", handler.GetItemByID)
		v1.POST("/item", handler.PostItems)
		v1.PATCH("/item/:id", handler.UpdateItems)
		v1.DELETE("/item/:id", handler.DeleteItems)

		// Delivey Item Entry
		v1.GET("/delivery-item", handler.GetDeliveryItem)
		v1.POST("/delivery-item", handler.PostDeliveryItem)
		v1.PATCH("/delivery-item/:id", handler.UpdateDeliveryItem)
		v1.DELETE("/delivery-item/:id", handler.DeleteDeliveryItem)

		// Client Entry — the company; Orders/Deliveries optionally link
		// to one via client_id (see Orders.go), but stay free-text-able.
		v1.GET("/client", handler.GetClients)
		v1.GET("/client/:id", handler.GetClientByID)
		v1.POST("/client", handler.PostClient)
		v1.PATCH("/client/:id", handler.UpdateClient)
		v1.DELETE("/client/:id", handler.DeleteClient)

		// Client Contact Entry — one-to-many POCs under a client, for
		// clients with multiple locations/departments.
		v1.GET("/client-contact", handler.GetClientContacts)
		v1.GET("/client-contact/by-client", handler.GetClientContactsByClient)
		v1.GET("/client-contact/:id", handler.GetClientContactByID)
		v1.POST("/client-contact", handler.PostClientContact)
		v1.PATCH("/client-contact/:id", handler.UpdateClientContact)
		v1.DELETE("/client-contact/:id", handler.DeleteClientContact)

		// Client Item Entry — each client's catalogue is fully
		// independent (no shared master price list).
		v1.GET("/client-item", handler.GetClientItems)
		v1.GET("/client-item/by-client", handler.GetClientItemsByClient)
		v1.GET("/client-item/:id", handler.GetClientItemByID)
		v1.POST("/client-item", handler.PostClientItem)
		v1.PATCH("/client-item/:id", handler.UpdateClientItem)
		v1.DELETE("/client-item/:id", handler.DeleteClientItem)
		v1.POST("/client-item/:id/photo", handler.UploadClientItemPhoto)
		v1.DELETE("/client-item/:id/photo", handler.DeleteClientItemPhoto)

		// One row per (client item, year); /grouped returns { [client_item_id]: Price[] }.
		v1.GET("/client-item-price", handler.GetClientItemPrices)
		v1.GET("/client-item-price/by-item", handler.GetClientItemPricesByItem)
		v1.GET("/client-item-price/grouped", handler.GetClientItemPricesGrouped)
		v1.POST("/client-item-price", handler.PostClientItemPrice)
		v1.PATCH("/client-item-price/:id", handler.UpdateClientItemPrice)
		v1.DELETE("/client-item-price/:id", handler.DeleteClientItemPrice)
	}

	// Live updates: each open tab listens here to hear about others' changes
	// at once (internal/live). Signed-in only, like the group above, but
	// without its ETag, which would hold this never-ending answer back.
	r.GET("/api/v1/events", mw.RequireAuth(), live.Stream)

	// An http.Server so a stop is graceful: on SIGTERM (every Docker stop and
	// update) it stops taking requests, lets those in flight finish (up to 20s;
	// compose allows 30s), then closes the database (after a last PRAGMA
	// optimize), folding the WAL back in.
	// ReadHeaderTimeout drops clients that never finish their headers; there's
	// no overall read timeout, since a photo upload on a slow phone takes a while.
	srv := &http.Server{
		Addr:              ":8000",
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// Live-update streams never end by themselves: end them as the stop
	// begins, so Shutdown isn't left waiting 20 seconds for them.
	srv.RegisterOnShutdown(live.Close)
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server failed: %v", err)
		}
	}()
	log.Println("Listening on :8000")

	<-stop.Done()
	log.Println("Stopping: finishing the requests in progress")
	ctx, done := context.WithTimeout(context.Background(), 20*time.Second)
	defer done()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("Stopped before every request finished: %v", err)
	}
	close(stopOptimizing)
	handler.Optimize(false) // SQLite's advice: once more before closing
	if sqlDB, err := handler.Connect().DB(); err == nil {
		if err := sqlDB.Close(); err != nil {
			log.Printf("Closing the database: %v", err)
		}
	}
	log.Println("Stopped cleanly")
}
