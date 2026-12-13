package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

func inferStaticMapKeysBuiltin(_ []Expr, args []ResolvedType, known []bool, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if len(args) != 1 || len(known) != 1 {
		return ResolvedType{}, false, nil
	}
	if known[0] && args[0].Name != typeAny && !staticMapType(args[0], types) {
		return ResolvedType{}, false, errors.New("map.keys expects a Map")
	}

	return ResolvedType{Name: typeList, Element: &ResolvedType{Name: typeString}}, true, nil
}

func inferStaticStringSplitBuiltin(_ []Expr, args []ResolvedType, known []bool, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if len(args) != 2 || len(known) != 2 {
		return ResolvedType{}, false, nil
	}
	for i, arg := range args {
		if known[i] && arg.Name != typeAny {
			if matches, ok := staticTypeAssignable(arg, ResolvedType{Name: typeString}, types); ok && !matches {
				return ResolvedType{}, false, fmt.Errorf("string.split argument %d expects String, got %s", i+1, staticTypeName(arg))
			}
		}
	}

	return ResolvedType{Name: typeList, Element: &ResolvedType{Name: typeString}}, true, nil
}

func evaluateMapKeysBuiltin(args []RuntimeValue) (RuntimeValue, error) {
	if len(args) != 1 || runtimeNodeContents(args[0]).Kind() != Map {
		return RuntimeValue{}, errors.New("map.keys expects a Map")
	}
	entries := runtimeNodeContents(args[0]).Entries()
	keys := make([]string, len(entries))
	for index, entry := range entries {
		keys[index] = entry.Key
	}
	slices.Sort(keys)

	return runtimeStringList(keys), nil
}

func evaluateStringSplitBuiltin(args []RuntimeValue) (RuntimeValue, error) {
	if len(args) != 2 || runtimeNodeContents(args[0]).Kind() != String || runtimeNodeContents(args[1]).Kind() != String {
		return RuntimeValue{}, errors.New("string.split expects two Strings")
	}
	value, separator := runtimeNodeContents(args[0]).TextValue(), runtimeNodeContents(args[1]).TextValue()
	if separator == "" {
		return RuntimeValue{}, errors.New("string.split separator cannot be empty")
	}
	if strings.Count(value, separator) >= maxIterations {
		return RuntimeValue{}, fmt.Errorf("string.split output exceeds %d items", maxIterations)
	}

	return runtimeStringList(strings.Split(value, separator)), nil
}

func runtimeStringList(values []string) RuntimeValue {
	result := RuntimeValue{Value: runtimeValueData{Kind: List}, List: make([]RuntimeValue, len(values))}
	for i, value := range values {
		result.List[i] = RuntimeValue{Value: runtimeValueData{Kind: String, Text: value}}
	}

	return result
}
