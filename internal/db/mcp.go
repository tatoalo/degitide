package db

import "time"

type MCPGrant struct {
	ID              string `gorm:"primaryKey"`
	ClientID        string
	Resource        string
	RedirectURI     string
	State           string
	Challenge       string
	Accounts        string
	ApprovalHash    string `gorm:"index"`
	CodeHash        string `gorm:"index"`
	AccessHash      string `gorm:"index"`
	RefreshHash     string `gorm:"index"`
	AccessExpiresAt time.Time
	ExpiresAt       time.Time
	CreatedAt       time.Time
}
