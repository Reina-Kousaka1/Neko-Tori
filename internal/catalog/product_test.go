package catalog

import (
	"strings"
	"testing"
)

func TestValidNailMetadataBoundsAndAllowlistsCatalogValues(t *testing.T) {
	valid := Product{Category: "nails", NailDesign: &NailDesign{
		Colors: []string{"#B7D6F2", "#F3E8FF"}, Shape: "almond", Length: "short",
		Design: "Ribbon shimmer", Finish: "pearl", Rarity: "rare", Season: "winter",
	}}
	if !valid.ValidNailMetadata() {
		t.Fatal("valid nail design metadata was rejected")
	}
	if !(Product{Category: "", NailDesign: nil}).ValidNailMetadata() {
		t.Fatal("legacy catalog product without optional nail metadata was rejected")
	}
	invalid := []Product{
		{Category: "nails"},
		{Category: "bows", NailDesign: valid.NailDesign},
		{Category: "nails", NailDesign: &NailDesign{Colors: []string{"red"}, Shape: "almond", Length: "short", Design: "Ribbon", Finish: "pearl", Rarity: "rare"}},
		{Category: "nails", NailDesign: &NailDesign{Colors: []string{"#000000", "#111111", "#222222", "#333333", "#444444"}, Shape: "almond", Length: "short", Design: "Ribbon", Finish: "pearl", Rarity: "rare"}},
		{Category: "nails", NailDesign: &NailDesign{Colors: []string{"#000000"}, Shape: "almond", Length: "short", Design: "@everyone", Finish: "pearl", Rarity: "rare"}},
		{Category: "nails", NailDesign: &NailDesign{Colors: []string{"#000000"}, Shape: "almond", Length: "short", Design: "Ribbon", Finish: "pearl", Rarity: "rare", Season: "monsoon"}},
	}
	for i, product := range invalid {
		if product.ValidNailMetadata() {
			t.Errorf("invalid metadata case %d was accepted", i)
		}
	}
}

func TestValidPreviewURLRejectsUnsafeOrUnboundedLinks(t *testing.T) {
	if !(Product{PreviewURL: "https://cdn.example.test/items/moon-bow.png"}).ValidPreviewURL() ||
		!(Product{}).ValidPreviewURL() {
		t.Fatal("valid or absent preview URL was rejected")
	}
	for _, value := range []string{
		"http://cdn.example.test/item.png",
		"https://user:password@cdn.example.test/item.png",
		"https://cdn.example.test/item.png?token=secret",
		"https://cdn.example.test/item.png#preview",
		"https://cdn.example.test/@everyone.png",
		"https://cdn.example.test:8443/item.png",
		"https://cdn.example.test/bad path.png",
		"https://",
		strings.Repeat("a", 513),
	} {
		if (Product{PreviewURL: value}).ValidPreviewURL() {
			t.Errorf("unsafe preview URL %q was accepted", value)
		}
	}
}
