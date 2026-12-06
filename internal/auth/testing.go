package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"strings"
)

func rsaGenerate() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) }

func splitDots(s string) []string { return strings.Split(s, ".") }
