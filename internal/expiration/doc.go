// Package expiration finds and cleans up expired shares and their content,
// abandoned uploads, stale access requests, expired download leases, and
// orphaned storage objects.
//
// Cleanup must be idempotent and safe to restart after partial failure.
package expiration
