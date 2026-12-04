package views

// adminServerAppName is the App's display name: its name, or its slug for
// an App stored before the name was.
func adminServerAppName(name, slug string) string {
	if name != "" {
		return name
	}
	return slug
}

// adminServerAppSlug is the slug shown under the name, "" when the name
// already is the slug.
func adminServerAppSlug(name, slug string) string {
	if name == "" || name == slug {
		return ""
	}
	return slug
}

// adminServerAppSlugOr is the App's slug, or its name when it has none.
func adminServerAppSlugOr(name, slug string) string {
	if slug != "" {
		return slug
	}
	return name
}
