// Package uploads coordinates upload sessions, quotas, and completion.
//
// The tus protocol may handle resumable transfer, but authorization, quota,
// lifecycle, and storage finalization remain owned by Clyp.
package uploads
