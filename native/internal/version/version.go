// Package version is the native binary's version string.
// Release builds override Version with -X.
package version

// Version is the native build's version. CI sets it from the git ref.
var Version = "0.1.0-native"
