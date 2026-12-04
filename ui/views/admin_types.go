package views

// AdminInviteRow is one issued invite on the admin user detail page.
type AdminInviteRow struct {
	ULID      string
	Email     string
	Status    string
	CreatedAt string
	ExpiresAt string
	// RedeemedAt/RedeemedByULID are set only for redeemed invites.
	// RedeemedByHandle resolves the redeemer's handle when the account still
	// exists; pages fall back to the ULID so a deleted redeemer stays legible.
	RedeemedAt       string
	RedeemedByULID   string
	RedeemedByHandle string
}

// AdminUserInvites is a user's invite posture for the admin user detail
// page: quota and impact stats plus every issued invite. Assembled by
// httpapi.Server.AdminUserInvites, the same source the JSON admin API and
// gsadmin read.
type AdminUserInvites struct {
	Quota     int
	Remaining int
	Unlimited bool
	// Sent/Accepted are the direct numbers; TransitiveAccepted is the size
	// of the whole invite subtree (#172).
	Sent               int
	Accepted           int
	TransitiveAccepted int
	Rows               []AdminInviteRow
}
