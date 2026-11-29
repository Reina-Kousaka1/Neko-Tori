package catalog

import "testing"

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
