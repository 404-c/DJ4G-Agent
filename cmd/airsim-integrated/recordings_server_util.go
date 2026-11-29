package main

import (
	"io"
	"strconv"
)

func itoa(n int64) string                            { return strconv.FormatInt(n, 10) }
func ioCopy(w io.Writer, r io.Reader) (int64, error) { return io.Copy(w, r) }
