package model

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAccountEmailConcurrentWriters(t *testing.T) {
	for _, fixture := range groupReservationDatabases(t) {
		t.Run(fixture.name, func(t *testing.T) {
			db := useGroupReservationDatabase(t, fixture)
			// A session binding and an OAuth insertion race on the same mailbox.
			suffix := common.GetUUID()[:10]
			email := suffix + "@example.test"
			owner := User{Username: "bind" + suffix, AffCode: suffix, Quota: 42}
			require.NoError(t, db.Create(&owner).Error)
			start := make(chan struct{})
			results := make(chan error, 2)
			go func() {
				<-start
				results <- BindEmailToUser(owner.Id, "  "+strings.ToUpper(email)+" ")
			}()
			go func() {
				<-start
				results <- db.Transaction(func(tx *gorm.DB) error {
					user := User{Username: "oauth" + suffix, Email: email}
					return user.InsertWithTx(tx, owner.Id)
				})
			}()
			close(start)
			first, second := <-results, <-results
			require.True(t, (first == nil) != (second == nil), "expected one successful writer, got %v and %v", first, second)
			matched, err := GetUniqueUserByEmail(email)
			require.NoError(t, err)
			require.Equal(t, email, matched.Email)
			if matched.Id == owner.Id {
				require.Equal(t, 42, matched.Quota)
			} else {
				require.Equal(t, owner.Id, matched.InviterId)
			}
			other := User{Username: "new" + suffix, Email: strings.ToUpper(email)}
			require.ErrorIs(t, other.Insert(0), ErrEmailAlreadyTaken)
			require.NoError(t, db.Delete(matched).Error)
			require.ErrorIs(t, other.Insert(0), ErrEmailAlreadyTaken)
			_, err = GetUniqueUserByEmail(email)
			require.ErrorIs(t, err, ErrEmailNotFound)
		})
	}
}

func TestAccountEmailLegacyLookup(t *testing.T) {
	for _, fixture := range groupReservationDatabases(t) {
		t.Run(fixture.name, func(t *testing.T) {
			db := useGroupReservationDatabase(t, fixture)
			domain := "@" + common.GetUUID()[:10] + ".test"
			create := func(local string) User {
				name := common.GetUUID()[:12]
				user := User{Username: name, AffCode: name, Email: local + domain}
				require.NoError(t, db.Create(&user).Error)
				return user
			}
			create("café")
			create("cafè")
			email := "cafe" + domain
			_, err := GetUniqueUserByEmail(email)
			require.ErrorIs(t, err, ErrEmailNotFound)
			legacy := create("  Cafe")
			login := User{Username: email, Password: "example-pass"}
			require.ErrorIs(t, login.ValidateAndFill(), ErrInvalidCredentials)
			require.NoError(t, ResetUserPasswordByEmail(strings.ToUpper(email), "example-pass"))
			for _, identifier := range []string{legacy.Username, " " + email + " "} {
				login = User{Username: identifier, Password: "example-pass"}
				require.NoError(t, login.ValidateAndFill())
				require.Equal(t, legacy.Id, login.Id)
			}
			create("CAFE")
			login = User{Username: email, Password: "example-pass"}
			require.ErrorIs(t, login.ValidateAndFill(), ErrInvalidCredentials)
			require.ErrorIs(t, ResetUserPasswordByEmail(email, "replacement"), ErrEmailAmbiguous)
		})
	}
}
