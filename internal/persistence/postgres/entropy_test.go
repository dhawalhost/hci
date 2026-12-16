package postgres_test

import (
	"io"
	"math/rand"
)

func newEntropy() io.Reader { return rand.New(rand.NewSource(1)) }
