package model

import (
	"strings"

	"gorm.io/gorm"
)

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func emailQuery(tx *gorm.DB, email string) *gorm.DB {
	return tx.Model(&User{}).Where("LOWER(TRIM(email)) = ?", NormalizeEmail(email))
}

func CountUsersByEmail(email string) (int64, error) {
	if NormalizeEmail(email) == "" {
		return 0, nil
	}
	var count int64
	err := emailQuery(DB.Unscoped(), email).Count(&count).Error
	return count, err
}

// claimEmail runs before other reads in the creation/binding transaction.
// The lock lasts through commit. Deleted accounts still reserve their address.
func claimEmail(tx *gorm.DB, email string, excludeID int) error {
	if email == "" {
		return nil
	}
	switch tx.Dialector.Name() {
	case "postgres":
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", email).Error; err != nil {
			return err
		}
	case "mysql":
		// InnoDB REPEATABLE READ protects the indexed gap even for a new address.
		var ids []int
		if err := tx.Raw("SELECT id FROM users WHERE email = ? FOR UPDATE", email).Scan(&ids).Error; err != nil {
			return err
		}
	case "sqlite":
		// Acquire the single writer before reading, avoiding a read-lock upgrade race.
		if err := tx.Exec("UPDATE users SET email = email WHERE 0").Error; err != nil {
			return err
		}
	}
	query := emailQuery(tx.Unscoped(), email)
	if excludeID > 0 {
		query = query.Where("id <> ?", excludeID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrEmailAlreadyTaken
	}
	return nil
}

func BindEmailToUser(userID int, email string) error {
	email = NormalizeEmail(email)
	if userID <= 0 || email == "" {
		return ErrEmailNotFound
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := claimEmail(tx, email, userID); err != nil {
			return err
		}
		result := tx.Model(&User{}).Where("id = ?", userID).Update("email", email)
		if result.Error == nil && result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return result.Error
	}); err != nil {
		return err
	}
	return invalidateUserCache(userID)
}

func GetUniqueUserByEmail(email string) (*User, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return nil, ErrEmailNotFound
	}
	var candidates []User
	if err := emailQuery(DB, email).Find(&candidates).Error; err != nil {
		return nil, err
	}
	// Accent-insensitive collations can return look-alikes before the real match.
	var matched *User
	for i := range candidates {
		if NormalizeEmail(candidates[i].Email) != email {
			continue
		}
		if matched != nil {
			return nil, ErrEmailAmbiguous
		}
		matched = &candidates[i]
	}
	if matched == nil {
		return nil, ErrEmailNotFound
	}
	return matched, nil
}
