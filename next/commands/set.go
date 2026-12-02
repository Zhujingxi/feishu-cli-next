package commands

import "github.com/larksuite/cli/extension/command"

const MountDomain = command.DomainApplication

func CommandSet() command.Set {
	return command.Set{
		Domain: command.ExtendDomain(MountDomain),
		Commands: []command.Command{
			command.Define(batchDefinition()),
			command.Define(guideDefinition()),
		},
	}
}

func metadata(name, description string, risk command.Risk) command.CommandMetadata {
	return command.CommandMetadata{
		Service:     MountDomain,
		Command:     name,
		Description: description,
		Risk:        risk,
		Authorization: command.AuthorizationDefinition{
			Identities: map[command.Identity]command.IdentityAuthorization{
				command.IdentityUser: {},
				command.IdentityBot:  {},
			},
		},
	}
}
