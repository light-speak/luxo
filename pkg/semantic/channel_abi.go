package semantic

// Native resolvers use model values and slices of model values in channels.
// A single nullable model already has the same pointer ABI in both contexts.
func nativeModelChannelPayload(element *ResolvedType) bool {
	return element != nil && element.Kind == TypeModel && (!element.Nullable || element.IsList)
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
