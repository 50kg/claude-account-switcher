package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows the app encrypts with Chromium's scheme: an AES-256 key stored in
// "Local State", protected by DPAPI for the current Windows user, and values
// prefixed "v10" followed by a 12-byte nonce, the ciphertext and a GCM tag.

var (
	keyMu  sync.Mutex
	keyVal []byte
)

// appKey loads the key once. A failed read is not kept: the file can be
// missing only until Claude has started, and the next check must find it
// without a restart of the switcher.
func appKey() ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if keyVal == nil {
		key, err := loadAppKey()
		if err != nil {
			return nil, err
		}
		keyVal = key
	}
	return keyVal, nil
}

func loadAppKey() ([]byte, error) {
	data, err := os.ReadFile(claudeDesktop().localStatePath())
	if errors.Is(err, os.ErrNotExist) {
		// The system error stays at the end: it names the folder that was searched.
		return nil, fmt.Errorf(tr("Claude's key file (Local State) was not found. Start Claude once, then try again: %w",
			"找不到 Claude 的密钥文件 Local State，请先启动一次 Claude 再重试：%w"), err)
	}
	if err != nil {
		return nil, err
	}
	var state struct {
		OSCrypt struct {
			EncryptedKey string `json:"encrypted_key"`
		} `json:"os_crypt"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	blob, err := base64.StdEncoding.DecodeString(state.OSCrypt.EncryptedKey)
	if err != nil || len(blob) < 6 || string(blob[:5]) != "DPAPI" {
		return nil, errors.New(tr("unexpected key format in Local State", "Local State 中的密钥格式不受支持"))
	}
	blob = blob[5:]
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func decryptValue(data []byte) ([]byte, error) {
	if len(data) < 3+12+16 || string(data[:3]) != "v10" {
		return nil, errors.New(tr("unexpected encrypted value format", "登录凭证的加密格式不受支持"))
	}
	key, err := appKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, data[3:15], data[15:], nil)
}

func encryptValue(plain []byte) ([]byte, error) {
	key, err := appKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte("v10"), nonce...)
	return gcm.Seal(out, nonce, plain, nil), nil
}
