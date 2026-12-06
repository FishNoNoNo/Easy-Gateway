package keypool

import "math/rand"

func randForTest() *rand.Rand { return rand.New(rand.NewSource(1)) }
