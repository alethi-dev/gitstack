package render

// PatchsetKind is the word gs prints for a patchset's kind. The server's
// names are git-flavored (fast_forward, force_push, rebase); people read
// the words gs push prints (extended, revised, rebased), everywhere a
// kind is shown to them.
func PatchsetKind(kind string) string {
	switch kind {
	case "fast_forward":
		return "extended"
	case "force_push":
		return "revised"
	case "rebase":
		return "rebased"
	default:
		return SafeLine(kind)
	}
}
