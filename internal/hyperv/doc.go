// Package hyperv holds the platform-neutral pieces of the Hyper-V driver: the
// PowerShell scripts that drive the Hyper-V cmdlets, parsing of their JSON
// output, and conversion of the video console thumbnail to PNG.
//
// Nothing here needs Windows to compile or to be unit tested. The only thing
// that talks to a real Hyper-V host is the Runner, which executes a script in
// PowerShell, and the Windows-only named pipe dialer.
package hyperv
