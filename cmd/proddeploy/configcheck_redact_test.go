package main

import "testing"

// The deploy redacts the storage block as it does the error.
func TestRedactCheckCoversStorage(t *testing.T) {
	vars := map[string]string{"GITSTACK_DATABASE_URL": "postgres://u:dbsecret@db/x"}
	res := redactCheck(ConfigCheck{
		Error:   "refused: postgres://u:dbsecret@db/x",
		Storage: &CheckStorage{Error: "bad postgres://u:dbsecret@db/x"},
	}, vars)
	if res.Storage == nil || res.Storage.Error != "bad <GITSTACK_DATABASE_URL>" || res.Error != "refused: <GITSTACK_DATABASE_URL>" {
		t.Fatalf("redacted %+v / %+v", res, res.Storage)
	}
}
