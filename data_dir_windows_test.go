package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A config.json without Local State next to it cannot be decrypted, so such a
// folder must not win over a complete one just because it was written later.
func TestLiveDataDirNeedsLocalState(t *testing.T) {
	root := t.TempDir()
	folder := func(name string, age time.Duration, config, key bool) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if config {
			write(t, filepath.Join(dir, "config.json"), `{}`)
			at := time.Now().Add(-age)
			if err := os.Chtimes(filepath.Join(dir, "config.json"), at, at); err != nil {
				t.Fatal(err)
			}
		}
		if key {
			write(t, filepath.Join(dir, "Local State"), `{}`)
		}
		return dir
	}
	complete := folder("complete", 3*time.Hour, true, true)
	newerComplete := folder("newer-complete", 2*time.Hour, true, true)
	leftover := folder("leftover", time.Minute, true, false)
	olderLeftover := folder("older-leftover", time.Hour, true, false)
	empty := folder("empty", 0, false, false)
	keyOnly := folder("key-only", 0, false, true)
	// A folder in place of the key file holds no key.
	keyIsFolder := folder("key-is-folder", time.Second, true, false)
	if err := os.Mkdir(filepath.Join(keyIsFolder, "Local State"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		dirs []string
		want string
	}{
		{"a newer leftover loses to a complete folder", []string{leftover, complete, empty}, complete},
		{"the order of the folders does not matter", []string{complete, leftover, empty}, complete},
		{"a folder named Local State is not a key file", []string{keyIsFolder, complete, empty}, complete},
		{"the newest complete folder wins", []string{complete, newerComplete, leftover}, newerComplete},
		{"without a complete folder the newest config.json wins", []string{olderLeftover, leftover, empty}, leftover},
		{"Local State alone is not a data folder", []string{keyOnly, olderLeftover, empty}, olderLeftover},
		{"without any config.json the last folder is used", []string{keyOnly, empty}, empty},
	} {
		if got := liveDataDir(tc.dirs); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, filepath.Base(got), filepath.Base(tc.want))
		}
	}
}

// The key file can appear after the first read, when Claude starts for the
// first time. The failed read says what to do and is not kept.
func TestAppKeyRetriesAfterMissingLocalState(t *testing.T) {
	useLanguage(t, "zh-CN")
	root := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(v, root)
	}
	keyMu.Lock()
	old := keyVal
	keyVal = nil
	keyMu.Unlock()
	t.Cleanup(func() {
		keyMu.Lock()
		keyVal = old
		keyMu.Unlock()
	})

	d := claudeDesktop()
	if d.dir != filepath.Join(root, "Claude") {
		t.Fatalf("test reads outside its folder: %s", d.dir)
	}
	write(t, d.configPath(), `{}`)
	for range 2 {
		_, err := appKey()
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing Local State: %v", err)
		}
		if msg := err.Error(); !strings.HasPrefix(msg, "找不到 Claude 的密钥文件 Local State，请先启动一次 Claude 再重试") || !strings.Contains(msg, d.localStatePath()) {
			t.Fatalf("the error must say what to do and where it looked: %q", msg)
		}
	}

	want := bytes.Repeat([]byte{0x5a}, 32)
	in := windows.DataBlob{Size: uint32(len(want)), Data: &want[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		t.Fatal(err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	blob := append([]byte("DPAPI"), unsafe.Slice(out.Data, out.Size)...)
	write(t, d.localStatePath(), `{"os_crypt":{"encrypted_key":"`+base64.StdEncoding.EncodeToString(blob)+`"}}`)

	got, err := appKey()
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the key was not read once the file existed: %v", err)
	}
	// A loaded key is kept, as before.
	if err := os.Remove(d.localStatePath()); err != nil {
		t.Fatal(err)
	}
	if got, err := appKey(); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("a loaded key must be kept: %v", err)
	}
}
