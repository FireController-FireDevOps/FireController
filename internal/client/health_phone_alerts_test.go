package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"testing"
)

func TestHealthPhoneAlertReadHonoursLimit(t *testing.T) {

	item := client.HealthPhoneAlert{ID: 1, Title: "Test", SentAt: "2026-12-23T00:00:00Z", Priority: "normal", Body: "message"}
	reply := client.HealthPhoneAlertList{Items: []client.HealthPhoneAlert{item}}
	c := statusClient(t, "health/phone-alerts?limit=1", &reply)
	if got, err := c.HealthPhoneAlerts(t.Context(), 1); err != nil || len(got.Items) != 1 {
		t.Fatal(got, err)
	}
	reply.Items = append(reply.Items, item)
	if _, err := c.HealthPhoneAlerts(t.Context(), 1); err == nil {
		t.Fatal("oversized page")
	}

}
