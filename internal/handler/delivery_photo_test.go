package handler

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func deliveryPhotoRouter() *gin.Engine {
	r := trashRouter()
	r.GET("/delivery-photo", GetDeliveryPhotos)
	r.POST("/delivery-photo", UploadDeliveryPhoto)
	r.DELETE("/delivery-photo/:id", DeleteDeliveryPhoto)
	r.GET("/history", GetHistory)
	return r
}

func sendDeliveryPhoto(t *testing.T, r *gin.Engine, delivery, filename string, content []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("delivery_id", delivery)
	part, err := form.CreateFormFile("photo", filename)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(content)
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/delivery-photo", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func photoFile(p dto.DeliveryPhoto) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(p.PhotoPath, deliveryPhotoURL), "?")
	return filepath.Join(deliveryPhotoDir, name)
}

func photosOf(t *testing.T, r *gin.Engine, delivery string) []dto.DeliveryPhoto {
	t.Helper()
	w := callOn(t, r, http.MethodGet, "/delivery-photo?delivery_id="+url.QueryEscape(delivery), "")
	var list []dto.DeliveryPhoto
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	return list
}

// A real photo is kept with its delivery and in its history, a fake one
// refused; deleting the photo, its delivery or its order can all be undone,
// file included.
func TestDeliveryPhotos(t *testing.T) {
	r := deliveryPhotoRouter()
	t.Cleanup(func() { os.RemoveAll(deliveryPhotoDir) })
	date := time.Date(2092, 1, 5, 0, 0, 0, 0, time.UTC)
	const id = "95/KMA/DO/92"
	orderId := "986/KMA/92"
	seed(t, &dto.Orders{Id: orderId, Date: date}, &dto.Delivery{Id: id, Type: "DO", Date: date, OrderId: &orderId})

	if w := sendDeliveryPhoto(t, r, id, "do.jpg", []byte("not a photo")); w.Code != http.StatusBadRequest {
		t.Errorf("fake photo: %d", w.Code)
	}
	if w := sendDeliveryPhoto(t, r, id, "do.pdf", testJPEG(t)); w.Code != http.StatusBadRequest {
		t.Errorf("not a photo's ending: %d", w.Code)
	}
	if w := sendDeliveryPhoto(t, r, "nope", "do.jpg", testJPEG(t)); w.Code != http.StatusNotFound {
		t.Errorf("unknown delivery: %d", w.Code)
	}
	if left, _ := os.ReadDir(deliveryPhotoDir); len(left) != 0 {
		t.Errorf("refused photos left %d files", len(left))
	}

	for _, f := range []struct {
		name    string
		content []byte
	}{{"do.JPG", testJPEG(t)}, {"do.png", testPNG(t)}} {
		if w := sendDeliveryPhoto(t, r, id, f.name, f.content); w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", f.name, w.Code, w.Body.String())
		}
	}
	photos := photosOf(t, r, id)
	if len(photos) != 2 || !strings.Contains(photos[0].PhotoPath, "?v=") {
		t.Fatalf("listed: %+v", photos)
	}
	onDisk := func(when string) {
		t.Helper()
		for _, p := range photos {
			if _, err := os.Stat(photoFile(p)); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
		}
	}
	onDisk("after uploading")
	// Two in a row read as one entry.
	if n := count(t, &dto.ChangeLog{}, "record_id = ? AND action = ? AND order_id = ?", id, "photo_added", orderId); n != 1 {
		t.Fatalf("%d history entries for the photos", n)
	}

	undo := deleteForRestore(t, r, "/delivery-photo/"+itoa(uint(photos[1].Id)))
	if got := photosOf(t, r, id); len(got) != 1 {
		t.Fatalf("%d photos after deleting one", len(got))
	}
	onDisk("after deleting one")
	restore(t, r, undo, http.StatusOK)

	for _, path := range []string{"/delivery/" + url.PathEscape(id), "/order/" + url.PathEscape(orderId)} {
		undo := deleteForRestore(t, r, path)
		if got := photosOf(t, r, id); len(got) != 0 {
			t.Fatalf("delete %s left %d photos", path, len(got))
		}
		restore(t, r, undo, http.StatusOK)
		if got := photosOf(t, r, id); len(got) != 2 || got[0].PhotoPath != photos[0].PhotoPath {
			t.Fatalf("undo of %s: %+v", path, got)
		}
		onDisk("after undoing " + path)
	}
}

// The sweep takes only old files that nothing can show again.
func TestSweepDeliveryPhotos(t *testing.T) {
	r := deliveryPhotoRouter()
	t.Cleanup(func() { os.RemoveAll(deliveryPhotoDir) })
	const id = "96/KMA/DO/92"
	seed(t, &dto.Delivery{Id: id, Type: "DO", Date: time.Now()})
	for range 2 {
		if w := sendDeliveryPhoto(t, r, id, "a.jpg", testJPEG(t)); w.Code != http.StatusCreated {
			t.Fatal(w.Body.String())
		}
	}
	photos := photosOf(t, r, id)
	deleteForRestore(t, r, "/delivery-photo/"+itoa(uint(photos[1].Id)))
	stray, fresh := filepath.Join(deliveryPhotoDir, "stray.jpg"), filepath.Join(deliveryPhotoDir, "fresh.jpg")
	os.WriteFile(stray, []byte("x"), 0o644)
	os.WriteFile(fresh, []byte("x"), 0o644)
	old := time.Now().Add(-60 * 24 * time.Hour)
	for _, f := range []string{stray, photoFile(photos[0]), photoFile(photos[1])} {
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	SweepDeliveryPhotos()
	for f, want := range map[string]bool{stray: false, fresh: true, photoFile(photos[0]): true, photoFile(photos[1]): true} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s kept = %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
}

// The work sheet's notes and designs are saved with the order; "nobody
// chose" (null) and "none" ([]) stay apart, and the history names designs.
func TestOrderWorkSheet(t *testing.T) {
	r := quotationRouter()
	sid := testSupplier(t)
	seed(t, &dto.Orders{Id: "985/KMA/92", Date: time.Now()})
	var supplier dto.Supplier
	if err := Connect().Where("id = ?", sid).First(&supplier).Error; err != nil {
		t.Fatal(err)
	}
	design := dto.SupplierDesign{SupplierId: uint64(supplier.Id), Name: "LOGO SPK"}
	seed(t, &design)
	t.Cleanup(func() { Connect().Delete(&design) })
	read := func() dto.Orders {
		var o dto.Orders
		if err := Connect().Where("id = ?", "985/KMA/92").First(&o).Error; err != nil {
			t.Fatal(err)
		}
		return o
	}
	patch := func(body string, want int) {
		t.Helper()
		if w := callOn(t, r, http.MethodPatch, "/order/"+url.PathEscape("985/KMA/92"), body); w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if o := read(); o.WorkDesigns != nil || o.WorkNotes != nil {
		t.Fatalf("a new order's sheet: %+v", o)
	}
	patch(`{"work_notes": "Benang putih", "work_designs": [`+itoa(uint(design.Id))+`]}`, http.StatusOK)
	if o := read(); o.WorkNotes == nil || len(o.WorkDesigns) != 1 || o.WorkDesigns[0] != design.Id {
		t.Fatalf("saved: %+v", o)
	}
	if n := count(t, &dto.ChangeLog{}, "record_id = ? AND changes LIKE ?", "985/KMA/92", "%LOGO SPK%"); n != 1 {
		t.Fatal("the history doesn't name the design")
	}
	patch(`{"work_designs": []}`, http.StatusOK)
	if o := read(); o.WorkDesigns == nil || len(o.WorkDesigns) != 0 {
		t.Fatalf("none on purpose: %#v", o.WorkDesigns)
	}
	patch(`{"work_designs": null}`, http.StatusOK)
	if o := read(); o.WorkDesigns != nil || o.WorkNotes == nil {
		t.Fatalf("back to nobody chose: %#v", o)
	}
	patch(`{"work_notes": "`+strings.Repeat("a", 5001)+`"}`, http.StatusBadRequest)
}
