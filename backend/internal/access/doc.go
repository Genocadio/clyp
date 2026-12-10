// Package access implements recipient authorization: numeric access codes,
// PIN verification, sender approval, and access claims.
//
// GET requests stay idempotent and never consume one-time allowances; explicit
// POST claims do.
package access
