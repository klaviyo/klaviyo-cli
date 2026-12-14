package cli

import "testing"

func TestHighRiskOpIDsExist(t *testing.T) {
	known := map[string]bool{}
	for _, ops := range [][]opSpec{resourceOps, betaResourceOps} {
		for _, op := range ops {
			known[op.OpID] = true
		}
	}
	for id := range highRiskOpIDs {
		if !known[id] {
			t.Errorf("high-risk op %q not found in op tables", id)
		}
	}
}

func TestRiskForRequest(t *testing.T) {
	tests := []struct {
		method, path string
		want         riskTier
	}{
		{"POST", "/api/campaign-send-jobs", riskHigh},
		{"post", "campaign-send-jobs/", riskHigh},
		{"DELETE", "/api/lists/abc123/", riskMedium},
		{"GET", "/api/profiles?x=1", riskLow},
		{"DELETE", "/api/not-a-real-endpoint/1", riskMedium},
		{"PATCH", "/api/campaign-message-schedule/abc", riskHigh},
		{"POST", "/api/campaign-send-jobs#x", riskHigh},
		{"POST", "/api//campaign-send-jobs", riskHigh},
		{"POST", "/api/campaign-send-jobs/.", riskHigh},
		{"POST", "/api/campaign%2Dsend-jobs", riskHigh},
		{"POST", "/api/lists/../campaign-send-jobs", riskHigh},
		{"POST", "/api/profile-subscription-bulk-delete-jobs", riskHigh},
		{"POST", "/api/profile-merge", riskHigh},
		{"POST", "api:x/../api/profile-merge", riskHigh},
		{"POST", "/api/profile-subscription-bulk-create-jobs", riskLow},
	}
	for _, tt := range tests {
		if got := riskForRequest(tt.method, tt.path); got != tt.want {
			t.Errorf("riskForRequest(%s, %s) = %v, want %v", tt.method, tt.path, got, tt.want)
		}
	}
}
