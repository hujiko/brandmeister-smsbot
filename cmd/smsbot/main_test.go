package main

import "testing"

func TestRunValidatesConfiguration(t *testing.T) {
	tests := []struct {
		name     string
		dmrID    string
		password string
		server   string
		wantErr  string
	}{
		{name: "missing ID", wantErr: "DMR_ID must be set to your registered BrandMeister DMR ID"},
		{name: "invalid ID", dmrID: "not-a-number", wantErr: "DMR_ID must be set to your registered BrandMeister DMR ID"},
		{name: "zero ID", dmrID: "0", wantErr: "DMR_ID must be set to your registered BrandMeister DMR ID"},
		{name: "missing password", dmrID: "1234567", wantErr: "BM_PASSWORD must be set to your BrandMeister password"},
		{name: "missing server", dmrID: "1234567", password: "secret", wantErr: "BM_SERVER must be set to a BrandMeister server hostname or host:port"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DMR_ID", tt.dmrID)
			t.Setenv("BM_PASSWORD", tt.password)
			t.Setenv("BM_SERVER", tt.server)

			err := run()
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("run() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
