package views

// ReviewCLA is an open lane review's CLA strip: the lane's owner reads the
// CLA and agrees from it, and everyone else sees whom the land waits on.
type ReviewCLA struct {
	// Path names the CLA file; URL opens it on the base branch.
	Path string
	URL  string
	// Owner is the lane owner's handle; Agreed, whether they agreed.
	Owner  string
	Agreed bool
	// Mine: the viewer is the lane's owner.
	Mine bool
	// CanAgree: the viewer is the lane's owner. The form posts Blob, the
	// file as HTML renders it, and Base to AgreeURL. HTML is "" when the
	// file could not be read.
	CanAgree bool
	HTML     string
	AgreeURL string
	Blob     string
	Base     string
	// Changed: the viewer's last agree was to a CLA edited since.
	Changed bool
	// UnknownAuthor is a commit author the land refuses (neither the
	// owner's email nor a writer's); "" for none.
	UnknownAuthor string
}

// claSettingsURL is where a contributor sees the emails their commits
// count under.
const claSettingsURL = "/settings#account"
