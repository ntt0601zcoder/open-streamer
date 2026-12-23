package soak

// guardShapes are the kinds of the shapes that text holds: "pbkdf2-hash",
// "pem-key", "home-path", "layout-path" on the layout's paths, and with
// headers also "authorization". Task 4b writes it; until then it finds none,
// so the guard finds known secrets only.
func guardShapes(text []byte, layout []string, headers bool) []string { return nil }
