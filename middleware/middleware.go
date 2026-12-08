// Package middleware provides the HTTP middleware that Laravel applications
// run by default, including [EncryptCookies], [StartSession],
// [ValidateCSRFToken], [TrustHosts], [HandleCORS], [SpoofMethods],
// [TrimStrings], [ConvertEmptyStrings], [ValidateSignature], [CacheHeaders],
// [Throttle], [SecurityHeaders], and [RequireFeature].
//
// Each configurable middleware is a struct whose zero value applies the
// default settings:
//
//	route.Middleware(middleware.CacheHeaders{Public: true, MaxAge: time.Hour}).
//		Get("/pricing", pricing.Show)
//
// A middleware's struct type is its identity in a middleware stack, so passing
// the zero-value struct removes or replaces it.
package middleware
