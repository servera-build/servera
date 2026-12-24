package agent

import "testing"

func TestMongoVersionRe(t *testing.T) {
	m := mongoVersionRe.FindStringSubmatch("db version v9.0.9\nBuild Info: {\n    \"version\": \"9.0.9\",\n")
	if m == nil || m[1] != "9.0.9" {
		t.Fatalf("got %v", m)
	}
	if m := mongoVersionRe.FindStringSubmatch("mysqld  Ver 9.7.4 for Linux"); m != nil {
		t.Fatalf("another server is not MongoDB: %v", m)
	}
}
