package pricing

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExactEnabledAndLegacyDefaults(t *testing.T) {
	legacy := ModelPrice{ModelPattern: "model", InputPrice: 1, Pool: "3p"}
	b, err := json.Marshal(legacy)
	if err != nil || !strings.Contains(string(b), `"enabled":true`) || !strings.Contains(string(b), `"match_type":"prefix"`) {
		t.Fatal(string(b), err)
	}
	var off ModelPrice
	if err := json.Unmarshal([]byte(`{"model_pattern":"model-x-pro","enabled":false,"input_price":90}`), &off); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]ModelPrice{legacy, {ModelPattern: "model-x", MatchType: "exact", InputPrice: 3}, off})
	if cat.Resolve("MODEL-X").InputPrice != 3 || cat.Resolve("model-x-pro").InputPrice != 1 || cat.Resolve("model-y").Pool != PoolClaudeGPT {
		t.Fatal("精确匹配、禁用或旧版前缀回退异常")
	}
}
