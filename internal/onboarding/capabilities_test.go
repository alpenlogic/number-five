package onboarding

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDiscoveryPreservesUnknownTracingAndAcceptsCallsOnlyService(t *testing.T) {
	yes, no := true, false
	for _, test := range []struct {
		name     string
		tracing  *bool
		contacts bool
	}{
		{"legacy-unknown", nil, true},
		{"developer", &yes, true},
		{"calls-only-production", &no, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				if r.URL.Path == "/service" {
					service := map[string]any{"protocolVersion": 3, "switchId": "d7q2m9x4d1f8a", "authentication": "bearer", "contactInbox": test.contacts}
					if test.tracing != nil {
						service["developmentTracing"] = *test.tracing
					}
					json.NewEncoder(w).Encode(service)
				} else if r.URL.Path != "/healthz" {
					t.Errorf("unexpected operation: %s", r.URL.Path)
				}
				return w.Result(), nil
			})}
			endpoint := openTest(t, t.TempDir(), client)
			caps, err := endpoint.Discover(context.Background())
			if err != nil || caps.ContactInbox != test.contacts {
				t.Fatalf("discovery: %+v, %v", caps, err)
			}
			raw, _ := json.Marshal(caps)
			var fields map[string]json.RawMessage
			json.Unmarshal(raw, &fields)
			value, present := fields["developmentTracing"]
			if test.tracing == nil {
				if present {
					t.Fatal("absent legacy capability must stay unknown, not false")
				}
			} else if !present || string(value) != map[bool]string{true: "true", false: "false"}[*test.tracing] {
				t.Fatalf("lost explicit tracing value: %s", raw)
			}
		})
	}
}

func TestEventsCapabilityCompleteOnlyWhenSaid(t *testing.T) {
	for body, want := range map[string]bool{
		`{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":true}`:  true,
		`{"dialToneMs":30000,"maxEventStreamsPerNumber":8,"complete":false}`: false,
		`{"dialToneMs":30000,"maxEventStreamsPerNumber":8}`:                  false,
	} {
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if r.URL.Path == "/service" {
				io.WriteString(w, `{"protocolVersion":3,"switchId":"d7q2m9x4d1f8a","authentication":"bearer","events":`+body+`}`)
			}
			return w.Result(), nil
		})}
		caps, err := openTest(t, t.TempDir(), client).Discover(context.Background())
		if err != nil || caps.Events == nil || caps.Events.Complete != want {
			t.Fatalf("%s: %+v %v", body, caps.Events, err)
		}
	}
}
