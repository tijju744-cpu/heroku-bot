package bot

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestKeyStoreEncryptedRoundTrip(t *testing.T) {
	store, err := newKeyStore("unused", "test-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{12345: "heroku-secret"}
	encrypted, err := store.Encrypted(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadEncrypted(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadEncrypted() = %#v, want %#v", got, want)
	}
}

func TestKeyStoreRejectsWrongEncryptionKey(t *testing.T) {
	store, err := newKeyStore("unused", "first-token")
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := store.Encrypted(map[int64]string{12345: "heroku-secret"})
	if err != nil {
		t.Fatal(err)
	}
	otherStore, err := newKeyStore("unused", "different-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherStore.LoadEncrypted(encrypted); err == nil {
		t.Fatal("expected decryption with the wrong key to fail")
	}
}

func TestKeyStoreLoadsEncryptedJSONFromEnvironment(t *testing.T) {
	store, err := newKeyStore("unused", "test-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"my-app": "https://github.com/acme/app"}
	encrypted, err := store.EncryptedJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOT_GITHUB_REPOS", encrypted)

	var got map[string]string
	err = store.LoadJSON(filepath.Join(t.TempDir(), "missing"), "BOT_GITHUB_REPOS", &got)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadJSON() = %#v, want %#v", got, want)
	}
}

func TestKeyStoreEncryptsGitHubTokens(t *testing.T) {
	store, err := newKeyStore("unused", "test-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{12345: "github-fine-grained-token"}
	encrypted, err := store.EncryptedJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encrypted, "github-fine-grained-token") {
		t.Fatal("encrypted token store contains the plaintext token")
	}
	var got map[int64]string
	if err := store.LoadJSONText(encrypted, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decrypted token store = %#v, want %#v", got, want)
	}
}
