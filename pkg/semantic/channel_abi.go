package semantic

// The legacy native ABI uses model values and wraps nullable nested channels.
func nativeChannelPayload(element *ResolvedType) bool {
	if element == nil {
		return false
	}
	return element.Kind == TypeModel && (!element.Nullable || element.IsList) ||
		element.Name == builtinChannelName && element.Nullable && !element.IsList
}

func conflictingModelChannelABI(left, right *ResolvedType) bool {
	if left == right || left == nil || right == nil || left.Name != right.Name ||
		left.IsList != right.IsList || len(left.TypeArgs) != len(right.TypeArgs) {
		return false
	}
	if left.legacyModelChannel != right.legacyModelChannel {
		leftElement, rightElement := left.TypeArgs[0], right.TypeArgs[0]
		return leftElement != nil && rightElement != nil && leftElement.Name == rightElement.Name && leftElement.IsList == rightElement.IsList &&
			leftElement.Nullable == rightElement.Nullable
	}
	for index, argument := range left.TypeArgs {
		if conflictingModelChannelABI(argument, right.TypeArgs[index]) {
			return true
		}
	}
	return false
}

// sameTypeIgnoringModelChannelABI compares the DSL types of discarded branches.
// Like sameResolvedTypeIgnoringNullability, only the outer nullability is ignored.
func sameTypeIgnoringModelChannelABI(left, right *ResolvedType) bool {
	if left.Name != right.Name || left.Kind != right.Kind || left.IsList != right.IsList {
		return false
	}
	if len(left.TypeArgs) == 0 || len(right.TypeArgs) == 0 {
		return true
	}
	if len(left.TypeArgs) != len(right.TypeArgs) {
		return false
	}
	for index, argument := range left.TypeArgs {
		other := right.TypeArgs[index]
		if argument != nil && other != nil && (argument.Nullable != other.Nullable || !sameTypeIgnoringModelChannelABI(argument, other)) {
			return false
		}
	}
	return true
}
