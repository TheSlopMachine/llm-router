package plugintest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSuites runs the .test.lua file of every plugin in testdata: the kits
// and the services of ctx, tested the way store plugins are.
func TestSuites(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.test.lua"))
	if err != nil || len(files) == 0 {
		t.Fatalf("test files = %v, %v", files, err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".test.lua")
		t.Run(name, func(t *testing.T) {
			tests, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			source, err := os.ReadFile(filepath.Join("testdata", name+".lua"))
			if err != nil {
				t.Fatal(err)
			}
			report, err := Run(context.Background(), Options{
				Source: source, Tests: []byte(strings.ReplaceAll(string(tests), "@PRIVATE_KEY@", privateKey(t))), TestName: filepath.Base(file),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, result := range report.Cases {
				if result.Failure != "" {
					t.Errorf("%s: %s", result.Name, result.Failure)
				}
			}
		})
	}
}

func privateKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))
}
