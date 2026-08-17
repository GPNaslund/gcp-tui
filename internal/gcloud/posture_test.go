package gcloud

import "testing"

func TestServiceAccountFromImpersonationURL(t *testing.T) {
	cases := map[string]string{
		"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/ro@p.iam.gserviceaccount.com:generateAccessToken": "ro@p.iam.gserviceaccount.com",
		"": "",
	}
	for in, want := range cases {
		if got := serviceAccountFromImpersonationURL(in); got != want {
			t.Errorf("serviceAccountFromImpersonationURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectFromServiceAccount(t *testing.T) {
	cases := map[string]string{
		"gcp-tui-ro@my-project-123456.iam.gserviceaccount.com": "my-project-123456",
		"someone@example.com": "",
		"not-an-email":        "",
		// Google-managed accounts live on other domains and have no project
		// in this sense; returning "" keeps the cross-project check quiet
		// rather than guessing.
		"service-123@gcp-sa-cloudsql.iam.gserviceaccount.com": "gcp-sa-cloudsql",
	}
	for in, want := range cases {
		if got := ProjectFromServiceAccount(in); got != want {
			t.Errorf("ProjectFromServiceAccount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNonEmptyLines(t *testing.T) {
	got := nonEmptyLines([]byte("roles/viewer\n\n  roles/editor  \n"))
	if len(got) != 2 || got[0] != "roles/viewer" || got[1] != "roles/editor" {
		t.Errorf("nonEmptyLines = %v", got)
	}
}
