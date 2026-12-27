package cli

import (
	"testing"

	"github.com/gpnaslund/gcp-tui/internal/config"
)

func TestDatabaseID(t *testing.T) {
	cases := []struct {
		name string
		env  config.Env
		want string
	}{
		{
			name: "standard connection name project:region:instance",
			env: config.Env{
				Project:  "my-project",
				Instance: "my-project:europe-north1:my-instance",
			},
			want: "my-project:my-instance",
		},
		{
			name: "no colon in instance (fallback)",
			env: config.Env{
				Project:  "proj",
				Instance: "bare-instance",
			},
			want: "proj:bare-instance",
		},
		{
			name: "instance field equals project:region:instance with hyphens",
			env: config.Env{
				Project:  "my-project-123456",
				Instance: "my-project-123456:europe-north2:app-staging",
			},
			want: "my-project-123456:app-staging",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := databaseID(&tc.env)
			if got != tc.want {
				t.Errorf("databaseID() = %q, want %q", got, tc.want)
			}
		})
	}
}
