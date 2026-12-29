package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func supplierDesignRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/supplier-design", GetSupplierDesigns)
	r.GET("/supplier-design/by-supplier", GetSupplierDesignsBySupplier)
	r.POST("/supplier-design", PostSupplierDesign)
	r.PATCH("/supplier-design/:id", UpdateSupplierDesign)
	r.DELETE("/supplier-design/:id", DeleteSupplierDesign)
	r.POST("/supplier-design/:id/photo", UploadSupplierDesignPhoto)
	r.DELETE("/supplier-design/:id/photo", DeleteSupplierDesignPhoto)
	return r
}

// A bordir/sablon design: created, listed, refused when it repeats the same
// name, placement and size, edited (null clears a field), given a real photo
// (a fake one is refused), and deleted along with its photo file.
func TestSupplierDesigns(t *testing.T) {
	r := supplierDesignRouter()
	sid := testSupplier(t)
	t.Cleanup(func() {
		Connect().Where("supplier_id = ?", sid).Delete(&dto.SupplierDesign{})
		os.RemoveAll(supplierDesignDir)
	})

	w := callOn(t, r, http.MethodPost, "/supplier-design", `{"supplier_id": `+sid+`, "name": "LOGO PT CONTOH", "placement": "DADA KIRI", "size": "7 CM", "price": 7500}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var d dto.SupplierDesign
	json.Unmarshal(w.Body.Bytes(), &d)
	id := itoa(uint(d.Id))

	// The same logo at another spot is another design; the same spot again isn't.
	if w := callOn(t, r, http.MethodPost, "/supplier-design", `{"supplier_id": `+sid+`, "name": "LOGO PT CONTOH", "placement": "PUNGGUNG", "size": "25 CM", "price": 22000}`); w.Code != http.StatusCreated {
		t.Errorf("same logo, other placement: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPost, "/supplier-design", `{"supplier_id": `+sid+`, "name": "LOGO PT CONTOH", "placement": "DADA KIRI", "size": "7 CM", "price": 1}`); w.Code != http.StatusConflict {
		t.Errorf("duplicate design: %d, want 409", w.Code)
	}
	if w := callOn(t, r, http.MethodPost, "/supplier-design", `{"supplier_id": `+sid+`, "name": "  "}`); w.Code != http.StatusBadRequest {
		t.Errorf("blank name: %d, want 400", w.Code)
	}

	w = callOn(t, r, http.MethodGet, "/supplier-design/by-supplier?supplier_id="+sid, "")
	var list []dto.SupplierDesign
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("by-supplier: %d designs, want 2", len(list))
	}

	if w := callOn(t, r, http.MethodPatch, "/supplier-design/"+id, `{"price": 8000, "size": null}`); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}
	var got dto.SupplierDesign
	Connect().First(&got, d.Id)
	if got.Price != 8000 || got.Size != nil || got.Placement == nil || *got.Placement != "DADA KIRI" {
		t.Errorf("after update: %+v", got)
	}

	// Photos: a fake is refused, a real one is kept and served from its own folder.
	if w := uploadFile(t, r, "/supplier-design/"+id+"/photo", "photo", "logo.jpg", []byte("not a photo")); w.Code != http.StatusBadRequest {
		t.Errorf("fake photo: %d, want 400", w.Code)
	}
	w = uploadFile(t, r, "/supplier-design/"+id+"/photo", "photo", "logo.png", testPNG(t))
	if w.Code != http.StatusOK {
		t.Fatalf("photo: %d %s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.PhotoPath == nil || !strings.HasPrefix(*got.PhotoPath, "/uploads/supplier-designs/"+id+".png") {
		t.Fatalf("photo path: %v", got.PhotoPath)
	}
	png, _ := designPhotoFile(*got.PhotoPath)
	if _, err := os.Stat(png); err != nil {
		t.Fatalf("photo not on disk: %v", err)
	}
	// A JPG in its place replaces the PNG's file too.
	w = uploadFile(t, r, "/supplier-design/"+id+"/photo", "photo", "logo.jpg", testJPEG(t))
	if w.Code != http.StatusOK {
		t.Fatalf("swap photo: %d %s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	file, _ := designPhotoFile(*got.PhotoPath)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("new photo not on disk: %v", err)
	}
	if _, err := os.Stat(png); !os.IsNotExist(err) {
		t.Errorf("old photo left on disk after a swap")
	}

	// Deleting the design takes its photo with it.
	if w := callOn(t, r, http.MethodDelete, "/supplier-design/"+id, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("photo still on disk after delete")
	}
	if w := callOn(t, r, http.MethodDelete, "/supplier-design/"+id, ""); w.Code != http.StatusNotFound {
		t.Errorf("second delete: %d, want 404", w.Code)
	}

	// A photo path that tries to leave the folder is never treated as a file.
	if _, ok := designPhotoFile("/uploads/supplier-designs/../../db.sqlite"); ok {
		t.Error("path traversal accepted")
	}
}

// A material with no brand, a design with no placement or size and a
// catalogue item with no size can't be added twice, or renamed onto one
// that's there: none (null) and "" are the same, though the unique indexes
// let any number of nulls in.
func TestCatalogueRowsWithAnEmptyFieldAreNotDuplicated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/supplier-material", PostSupplierMaterial)
	r.PATCH("/supplier-material/:id", UpdateSupplierMaterial)
	r.POST("/supplier-design", PostSupplierDesign)
	r.PATCH("/supplier-design/:id", UpdateSupplierDesign)
	r.POST("/client-item", PostClientItem)
	r.PATCH("/client-item/:id", UpdateClientItem)
	sup := dto.Supplier{SupplierName: "DUPE TEST SUPPLIER", SupplierCategory: "general_supplier"}
	cl := dto.Client{ClientName: "DUPE TEST CLIENT"}
	seed(t, &sup, &cl)
	s, k := strconv.FormatUint(sup.Id, 10), strconv.FormatUint(cl.Id, 10)

	post := func(path, body string) uint64 {
		t.Helper()
		w := callOn(t, r, http.MethodPost, path, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("POST %s %s: %d %s", path, body, w.Code, w.Body.String())
		}
		var row struct{ Id uint64 }
		json.Unmarshal(w.Body.Bytes(), &row)
		return row.Id
	}
	refused := func(method, path, body string) {
		t.Helper()
		if w := callOn(t, r, method, path, body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has") {
			t.Errorf("%s %s %s: %d %s", method, path, body, w.Code, w.Body.String())
		}
	}

	post("/supplier-material", `{"supplier_id": `+s+`, "name": "KAIN", "brand": null}`)
	refused(http.MethodPost, "/supplier-material", `{"supplier_id": `+s+`, "name": "KAIN", "brand": null}`)
	refused(http.MethodPost, "/supplier-material", `{"supplier_id": `+s+`, "name": "KAIN", "brand": ""}`)
	other := post("/supplier-material", `{"supplier_id": `+s+`, "name": "KAIN", "brand": "ACME"}`)
	refused(http.MethodPatch, "/supplier-material/"+strconv.FormatUint(other, 10), `{"brand": null}`)

	post("/supplier-design", `{"supplier_id": `+s+`, "name": "LOGO"}`)
	refused(http.MethodPost, "/supplier-design", `{"supplier_id": `+s+`, "name": "LOGO", "placement": null, "size": null}`)
	other = post("/supplier-design", `{"supplier_id": `+s+`, "name": "LOGO 2"}`)
	refused(http.MethodPatch, "/supplier-design/"+strconv.FormatUint(other, 10), `{"name": "LOGO"}`)

	post("/client-item", `{"client_id": `+k+`, "item_name": "KAOS", "size": null}`)
	refused(http.MethodPost, "/client-item", `{"client_id": `+k+`, "item_name": "KAOS", "size": ""}`)
	other = post("/client-item", `{"client_id": `+k+`, "item_name": "KAOS", "size": "L"}`)
	refused(http.MethodPatch, "/client-item/"+strconv.FormatUint(other, 10), `{"size": null}`)

	if n := count(t, &dto.SupplierMaterial{}, "supplier_id = ? AND name = ?", sup.Id, "KAIN"); n != 2 {
		t.Errorf("%d KAIN materials, want 2 (none and ACME)", n)
	}
	if n := count(t, &dto.SupplierDesign{}, "supplier_id = ? AND name = ?", sup.Id, "LOGO"); n != 1 {
		t.Errorf("%d LOGO designs, want 1", n)
	}
	if n := count(t, &dto.ClientItem{}, "client_id = ? AND item_name = ?", cl.Id, "KAOS"); n != 2 {
		t.Errorf("%d KAOS items, want 2 (no size and L)", n)
	}
}

// A colour given the code of another of its material's colours is a 409
// saying so, as on create, not a 500.
func TestColourRenamedOntoATakenCodeIsAConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.PATCH("/supplier-material-color/:id", UpdateSupplierMaterialColor)
	sup := dto.Supplier{SupplierName: "COLOUR CODE SUPPLIER", SupplierCategory: "general_supplier"}
	seed(t, &sup)
	mat := dto.SupplierMaterial{SupplierId: sup.Id, Name: "KAIN WARNA"}
	seed(t, &mat)
	red := dto.SupplierMaterialColor{SupplierMaterialId: mat.Id, Code: "R01"}
	blue := dto.SupplierMaterialColor{SupplierMaterialId: mat.Id, Code: "B01"}
	seed(t, &red, &blue)

	w := callOn(t, r, http.MethodPatch, "/supplier-material-color/"+strconv.FormatUint(blue.Id, 10), `{"code": "R01"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has a colour with this code") {
		t.Errorf("code taken: %d %s", w.Code, w.Body.String())
	}
}
