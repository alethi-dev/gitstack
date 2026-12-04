package billing

import "testing"

func TestDashboardCustomerURL(t *testing.T) {
	tests := []struct {
		name       string
		customerID string
		testMode   bool
		want       string
	}{
		{"live mode", "cus_1", false, "https://dashboard.stripe.com/customers/cus_1"},
		{"test mode", "cus_1", true, "https://dashboard.stripe.com/test/customers/cus_1"},
		{"empty customer id, live", "", false, ""},
		{"empty customer id, test", "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DashboardCustomerURL(tt.customerID, tt.testMode); got != tt.want {
				t.Errorf("DashboardCustomerURL(%q, %v) = %q, want %q", tt.customerID, tt.testMode, got, tt.want)
			}
		})
	}
}
