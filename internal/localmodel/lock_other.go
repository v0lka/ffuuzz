//go:build !darwin && !linux

package localmodel

func assetLock(string) (func(), error) { return nil, ErrUnsupported }
