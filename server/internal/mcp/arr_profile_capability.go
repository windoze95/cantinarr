package mcp

import "github.com/windoze95/cantinarr-server/internal/instance"

type profileChangeProposal struct {
	Service            string
	InstanceID         string
	InstanceBinding    instance.ArrSettingsFingerprint
	ProfileID          int
	ProfileName        string
	ProfileHash        [32]byte
	DesiredProfileHash [32]byte
	CustomFormatHash   [32]byte
	LanguageHash       [32]byte
	HasLanguageHash    bool
	Plan               profileChangePlan
	Diff               []string
}
