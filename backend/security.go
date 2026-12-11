package backend

import "net/http"

// SecurityHeadersMiddleware sets defensive security headers on every
// response, including error and method-not-allowed responses. Apply it as
// the outermost handler so all mux routes are covered.
//
// CSP notes:
//   - style-src keeps 'unsafe-inline' because renderFeedCard and the admin
//     UI emit inline style attributes (e.g. style="--accent: ..."); it also
//     allows fonts.googleapis.com because styles.css @imports the web fonts.
//   - font-src allows fonts.gstatic.com, where those stylesheets load the
//     font files from (font-src would otherwise fall back to default-src).
//   - script-src stays 'self': all JS lives in external files
//     (auth.js, scripts.js, admin.js).
//   - img-src allows data: for inline data-URI images; feed favicons are
//     not rendered, so no remote image sources exist.
//   - frame-ancestors 'none' plus X-Frame-Options: DENY for older browsers.
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
			h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}
