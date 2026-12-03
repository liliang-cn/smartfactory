package auth

import "testing"

// The retired reporter role: no new token takes it; one stored with it still reads, a visitor everywhere.
func TestReporterRetired(t *testing.T) {
	if _, err := ParseRole("reporter"); err == nil {
		t.Fatal("a new reporter token was allowed")
	}
	r, err := storedRole("reporter")
	if err != nil || r != Reporter || !r.Narrow() {
		t.Fatalf("stored: %v %v", r, err)
	}
	w := Who{Name: "前厅摄像头", Role: Reporter, Companies: []string{"qianyu"}, Key: "k"}
	if w.Can("qianyu", Member) || w.Orders("qianyu", false) {
		t.Error("a retired reporter can do more than a visitor")
	}
}
