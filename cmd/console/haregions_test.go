package main

import (
	"reflect"
	"testing"
)

func TestHARegionsList(t *testing.T) {
	for in, want := range map[string][]string{
		"":            nil,
		" , ":         nil,
		"ie":          {"ie"},
		" ie, uk ,,x": {"ie", "uk", "x"},
	} {
		if got := haRegionsList(in); !reflect.DeepEqual(got, want) {
			t.Errorf("haRegionsList(%q) = %v, want %v", in, got, want)
		}
	}
}
