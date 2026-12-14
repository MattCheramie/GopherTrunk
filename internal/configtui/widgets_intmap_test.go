package configtui

import (
	"reflect"
	"testing"
)

// TestIntMapRoundTrip: gain_elements (#1431) edits inline as "NAME=value".
func TestIntMapRoundTrip(t *testing.T) {
	var m map[string]int
	fv := reflect.ValueOf(&m).Elem()
	if err := setIntMap(fv, "VGA=5, lna: 15 ; MIX = 0"); err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"VGA": 5, "lna": 15, "MIX": 0}; !reflect.DeepEqual(m, want) {
		t.Fatalf("parsed %v, want %v", m, want)
	}
	if got := intMapText(fv); got != "MIX=0, VGA=5, lna=15" {
		t.Errorf("intMapText = %q", got)
	}
	if err := setIntMap(fv, "VGA=x"); err == nil {
		t.Error("VGA=x accepted")
	}
	if err := setIntMap(fv, ""); err != nil || m != nil {
		t.Errorf("empty text: err %v, map %v; want nil map", err, m)
	}
}
