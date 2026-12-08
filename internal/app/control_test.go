package app

import (
	"errors"
	"testing"
)

func TestControlErrorKeepsDeliveryHostCode(t *testing.T) {
	var got *Error
	if !errors.As(controlError(errors.New("DELIVERY_HOST_ACTIVE")), &got) || got.Code != "DELIVERY_HOST_ACTIVE" {
		t.Fatalf("controlError = %v, want DELIVERY_HOST_ACTIVE", got)
	}
}
