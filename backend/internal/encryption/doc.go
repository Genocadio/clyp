// Package encryption defines the versioned end-to-end encryption envelope and
// segmented authenticated encryption used by the browser.
//
// The segment construction is pending cryptographic review; it must not be
// coupled to upload chunks or storage multipart boundaries.
package encryption
