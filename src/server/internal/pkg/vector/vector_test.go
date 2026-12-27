package vector

import "testing"

func TestHelpers(t *testing.T) {
	if CosineDistanceExpr("items.v") != `"items"."v" <=> ?` || CosineDistanceExpr(`v"; DROP`) != `"v""; DROP" <=> ?` {
		t.Fatal("identifier quoting")
	}
	if WithHNSWSearch(nil, 0, true) == nil {
		t.Fatal("invalid efSearch")
	}
}
