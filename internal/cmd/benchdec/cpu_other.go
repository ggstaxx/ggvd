//go:build !unix

package main

import "time"

// cpu is not measured on this system.
func cpu() time.Duration { return 0 }
