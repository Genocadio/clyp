// Package capabilities issues and validates scoped, expiring capabilities.
//
// Capability types include creator/management, recipient, participant, upload,
// download, and device pairing. Internal IDs are never secrets; capability
// tokens are.
package capabilities
