package main

import ()

// provider_serial_arch.go — serial-console installer driver.

// --- Arch Linux serial-driven pacstrap ---------------------------------
//
// serialDriver is the opt-in capability for providers with no answer
// file at all: they steer the live install environment by typing
// commands on the serial console. awaitInstall hands them control
// instead of waiting for a completion signal.
