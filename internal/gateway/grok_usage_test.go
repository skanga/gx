package gateway

import "testing"

func TestGrokMonthlyAndEmptyBilling(t *testing.T) {
	u, err := parseGrokBilling([]byte(`{"config":{"monthlyLimit":{"val":"10000"},"used":{"val":2500},"prepaidBalance":{},"productUsage":[{"product":"PRODUCT_CHAT"}]}}`))
	if err != nil || *u.Period != "monthly" || *u.Used != 25 || *u.Prepaid != 0 || len(u.Products) != 1 || u.Products[0].Used != 0 {
		t.Fatal(u, err)
	}
	u, err = parseGrokBilling([]byte(`{"config":null}`))
	if err != nil || u.Used != nil || u.Prepaid != nil || u.Products == nil {
		t.Fatal(u, err)
	}
	for _, body := range []string{`null`, `[]`, `{"config":{"onDemandCap":{"val":1e20}}}`, `{"config":{"creditUsagePercent":10001}}`, `{"config":{"productUsage":[{"product":"PRODUCT_CHAT","usagePercent":-1}]}}`} {
		if _, err := parseGrokBilling([]byte(body)); err == nil {
			t.Fatal("accepted invalid billing", body)
		}
	}
}

func TestGrokProductMissingAndNull(t *testing.T) {
	for _, row := range []string{"null", `{"product":null}`, `{"product":1}`, "{}"} {
		_, err := parseGrokBilling([]byte(`{"config":{"productUsage":[` + row + `]}}`))
		if (err == nil) != (row == "{}") {
			t.Fatal(row, err)
		}
	}
}
