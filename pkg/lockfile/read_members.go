package lockfile

// Fixed members are checked with one bit per key, independent of wire IDs.
type lockMember uint32

const (
	lockVersion lockMember = 1 << iota
	lockNextAPIID
	lockModels
	lockTypes
	lockEvents
	lockEnums
	lockApis
	lockRetiredParams
	lockService
	lockKind
	lockNext
	lockFields
	lockID
	lockParams
	lockResult
	lockMode
	lockAccess
	lockType
	lockMissing
	lockRole
	lockSource
	lockPolicy
	lockDefault
	lockFilters
	lockSorters
)

func lockMemberFor(name string) lockMember {
	switch name {
	case "service":
		return lockService
	case "kind":
		return lockKind
	case "next":
		return lockNext
	case "fields":
		return lockFields
	case "id":
		return lockID
	case "params":
		return lockParams
	case "result":
		return lockResult
	case "mode":
		return lockMode
	case "access":
		return lockAccess
	case "type":
		return lockType
	case "missing":
		return lockMissing
	case "role":
		return lockRole
	case "source":
		return lockSource
	case "policy":
		return lockPolicy
	case "default":
		return lockDefault
	case "filters":
		return lockFilters
	case "sorters":
		return lockSorters
	}
	return lockRootMember(name)
}

func lockRootMember(name string) lockMember {
	switch name {
	case "version":
		return lockVersion
	case "next_api_id":
		return lockNextAPIID
	case "models":
		return lockModels
	case "types":
		return lockTypes
	case "events":
		return lockEvents
	case "enums":
		return lockEnums
	case "apis":
		return lockApis
	case "retired_params":
		return lockRetiredParams
	}
	return 0
}
