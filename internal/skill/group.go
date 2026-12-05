package skill

// Group skills require an explicit maintainer review, a read-only contract,
// and a public group scope. Enabling a package alone does not approve it.
func GroupReadable(pkg Package) bool {
	reviewed, _ := pkg.Frontmatter["group_reviewed"].(bool)
	readonly, _ := pkg.Frontmatter["read_only"].(bool)
	scope, _ := pkg.Frontmatter["chat_scope"].(string)
	return pkg.Enabled && reviewed && readonly && (scope == "group" || scope == "all")
}
