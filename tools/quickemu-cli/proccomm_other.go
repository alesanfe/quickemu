//go:build !darwin

package main

func procCommPlatform(pid int) string {
	return ""
}
