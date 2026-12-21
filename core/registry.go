package core

import (
	"fmt"
	"maps"

	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/registry"
)

// The registries core keeps — every package-level variable a registration function writes — are registered once, at
// init, and sealed at their first use (internal/registry): SetValueType, ModuleBuilder.Register, RegisterEnum /
// RegisterEnumOf and SetHostVersion refuse after the first compile, decode or run.

// sealedError is the refusal of a registration after the seal; origin opens the message, as each registration's
// other refusals are opened.
func sealedError(origin string) error {
	return errs.NewHostError(fmt.Sprintf("(%s) %s", origin, registry.SealedMessage))
}

// registrySnapshot is a copy of every registry core keeps, taken at the first seal. enumRegistrations is left out
// on purpose: it only counts, and a registration after a reset must not take the serial of an enum the reset
// dropped (two registrations of one name are told apart by it, Enum.qualifiedName).
type registrySnapshot struct {
	valueTypes       [256]ValueTypeDescr
	builtinFunctions [256 * ModuleSlotSize]*BuiltinFunction
	embedderTypes    [256]bool
	hostVersion      Version
	hostVersionSet   bool
	typeNames        map[string]TypeIDSet
	staticTypeNames  [256]string
	moduleDefs       [256]*ModuleDef
	moduleByName     map[string]*ModuleDef
	typeOwners       [256]*ModuleDef
	registeredEnums  map[string]*Enum
}

func init() {
	registry.Participate(func() func() {
		s := &registrySnapshot{
			valueTypes:       ValueTypes,
			builtinFunctions: BuiltinFunctions,
			embedderTypes:    embedderTypes,
			hostVersion:      hostVersion,
			hostVersionSet:   hostVersionSet,
			typeNames:        maps.Clone(typeNames),
			staticTypeNames:  *staticTypeNames,
			moduleDefs:       moduleDefs,
			moduleByName:     maps.Clone(moduleByName),
			typeOwners:       typeOwners,
			registeredEnums:  maps.Clone(registeredEnums),
		}
		return s.restore
	})
}

// restore puts the snapshot back: the arrays by value, the maps as fresh copies, so a registration after the restore
// never writes into the snapshot.
func (s *registrySnapshot) restore() {
	ValueTypes = s.valueTypes
	BuiltinFunctions = s.builtinFunctions
	embedderTypes = s.embedderTypes
	hostVersion = s.hostVersion
	hostVersionSet = s.hostVersionSet
	typeNames = maps.Clone(s.typeNames)
	*staticTypeNames = s.staticTypeNames
	moduleDefs = s.moduleDefs
	moduleByName = maps.Clone(s.moduleByName)
	typeOwners = s.typeOwners
	registeredEnums = maps.Clone(s.registeredEnums)
}
