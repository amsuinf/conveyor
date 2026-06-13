package order

import "testing"

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		order   Order
		wantErr error
	}{
		{"happy path", Order{Item: "widget", Quantity: 3}, nil},
		{"empty item", Order{Item: "", Quantity: 3}, ErrEmptyItem},
		{"zero qty", Order{Item: "widget", Quantity: 0}, ErrBadQuantity},
		{"too many", Order{Item: "widget", Quantity: 1001}, ErrBadQuantity},
		{"boundary low", Order{Item: "widget", Quantity: 1}, nil},
		{"boundary high", Order{Item: "widget", Quantity: 1000}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.order.Validate(); got != tc.wantErr {
				t.Fatalf("Validate() = %v, want %v", got, tc.wantErr)
			}
		})
	}
}
