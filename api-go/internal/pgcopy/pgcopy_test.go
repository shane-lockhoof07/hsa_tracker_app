package pgcopy

import (
	"database/sql"
	"strings"
	"testing"
)

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func TestConvert(t *testing.T) {
	r := pgRow{ID: 3, UserID: ns("household"), Vendor: ns("CVS"), Total: ns("12.30"), Date: ns("2026-03-04"),
		Status: ns("Partially"), Qualified: ns("true"), ImagePath: ns("/data/hsa/used/2026/1_a.jpg"),
		Used: ns("true"), UsedDate: ns("2026-05-01 10:11:12.123456"), CreatedAt: ns("2026-03-05 01:02:03")}
	got, notes, err := convert(r)
	if err != nil || len(notes) != 0 {
		t.Fatal(err, notes)
	}
	if got.Total != 1230 || got.ImagePath != "used/2026/1_a.jpg" || !got.Used || got.UsedDate.Nanosecond() != 123456000 ||
		got.CreatedAt.Location().String() != "UTC" || got.DeletedAt != nil || got.UseReason != nil {
		t.Fatalf("%+v", got)
	}
}

func TestConvertFillsGapsAndNotesThem(t *testing.T) {
	r := pgRow{ID: 1, UserID: ns("household"), Total: ns("5"), Qualified: ns("false"), CreatedAt: ns("2026-01-02 03:04:05")}
	got, notes, err := convert(r)
	if err != nil {
		t.Fatal(err)
	}
	if got.Date != "2026-01-02" || got.Status != "No" || got.ImagePath != "" || len(notes) != 2 {
		t.Fatalf("%+v %v", got, notes)
	}
}

func TestConvertRefusesSurprises(t *testing.T) {
	base := pgRow{ID: 1, UserID: ns("u"), Total: ns("1"), CreatedAt: ns("2026-01-02 03:04:05"), Status: ns("Yes")}
	bad := []func(*pgRow){
		func(r *pgRow) { r.ImagePath = ns("/etc/passwd") },
		func(r *pgRow) { r.Total = ns("1.005") },
		func(r *pgRow) { r.CreatedAt = sql.NullString{} },
		func(r *pgRow) { r.UserID = sql.NullString{} },
	}
	for i, mutate := range bad {
		r := base
		mutate(&r)
		if _, _, err := convert(r); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if !strings.HasSuffix(OldRoot, "/") {
		t.Fatal("prefix must end in a slash so /data/hsa-other is not accepted")
	}
}
