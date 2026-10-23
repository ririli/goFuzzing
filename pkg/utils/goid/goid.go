// Package goid reads the same runtime.Stack header used by the tracing hooks.
package goid

import "runtime"

func Current() int {
	var buffer [64]byte
	n := runtime.Stack(buffer[:], false)
	return parse(buffer[:n])
}

func parse(header []byte) int {
	const prefix = "goroutine "
	if len(header) <= len(prefix) || string(header[:len(prefix)]) != prefix {
		return 0
	}
	id := 0
	for _, digit := range header[len(prefix):] {
		if digit < '0' || digit > '9' {
			break
		}
		id = id*10 + int(digit-'0')
	}
	return id
}
