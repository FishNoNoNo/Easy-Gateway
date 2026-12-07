package jobrunner

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

func randHex(n int) string {
	b := make([]byte, (n+1)/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

// NewID returns a gateway job id: a UTC timestamp plus random hex.
func NewID() string {
	return time.Now().UTC().Format("20060102150405") + "-" + randHex(8)
}
