package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const migrationGenerationLockPath = "migrations/.luxo-migrate.lock"

// The descriptor stays open until release. Cache its identity, but always
// inspect the current directory entry, including its type and length.
type generationLock struct {
	file *os.File
	info os.FileInfo
}

func withMigrationDirectory(ctx context.Context, generate func(*os.Root) error) error {
	return withGenerationFile(ctx, migrationGenerationLockPath, func(root *os.Root, lock generationLock) error {
		return runLockedMigration(ctx, root, lock, generate)
	})
}

func runLockedMigration(ctx context.Context, root *os.Root, lock generationLock, generate func(*os.Root) error) (err error) {
	dir, err := root.OpenRoot("migrations")
	if err != nil {
		return errors.Join(err, lock.release(root, migrationGenerationLockPath))
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	name := filepath.Base(migrationGenerationLockPath)
	defer func() { err = errors.Join(err, lock.release(dir, name)) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := lock.checkOwner(root, migrationGenerationLockPath); err != nil {
		return err
	}
	return generate(dir)
}

func withGenerationLock(ctx context.Context, path string, generate func(*os.Root) error) error {
	return withGenerationFile(ctx, path, func(root *os.Root, lock generationLock) (err error) {
		defer func() { err = errors.Join(err, lock.release(root, path)) }()
		if err := ctx.Err(); err != nil {
			return err
		}
		return generate(root)
	})
}

func withGenerationFile(ctx context.Context, path string, generate func(*os.Root, generationLock) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	directory := filepath.Dir(path)
	var created os.FileInfo
	if err := ensureGenerationDirectory(root, directory, &created); err != nil {
		return err
	}
	defer func() {
		if err != nil && created != nil {
			current, statErr := root.Lstat(directory)
			if statErr == nil && os.SameFile(created, current) {
				err = errors.Join(err, root.Remove(directory))
			} else {
				err = errors.Join(err, statErr)
			}
		}
	}()
	lock, err := lockGenerationPath(ctx, root, path, &created)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.file.Close()) }()
	return generate(root, lock)
}

func (lock generationLock) checkOwner(root *os.Root, path string) error {
	current, err := lock.current(root, path)
	if err != nil {
		return err
	}
	if !current {
		return fmt.Errorf("generation lock changed: %s", path)
	}
	return nil
}

func (lock generationLock) release(root *os.Root, path string) error {
	// Keep the descriptor locked until the directory entry we own is gone.
	if err := lock.checkOwner(root, path); err != nil {
		return err
	}
	return root.Remove(path)
}

func ensureGenerationDirectory(root *os.Root, directory string, created *os.FileInfo) error {
	if err := root.Mkdir(directory, 0755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	// An empty replacement at the same path belongs to its creator.
	info, err := root.Lstat(directory)
	*created = info
	return err
}

func lockGenerationPath(ctx context.Context, root *os.Root, path string, created *os.FileInfo) (generationLock, error) {
	for {
		if err := ctx.Err(); err != nil {
			return generationLock{}, err
		}
		file, err := openGenerationLock(root, path)
		if errors.Is(err, os.ErrNotExist) {
			directory := filepath.Dir(path)
			if err := ensureGenerationDirectory(root, directory, created); err != nil {
				return generationLock{}, err
			}
			// Mkdir reports EEXIST for a dangling directory link. A retry
			// cannot create the lock until the directory actually resolves.
			if _, err := root.Stat(directory); err != nil {
				return generationLock{}, err
			}
			continue
		}
		if err != nil {
			return generationLock{}, err
		}
		if err = waitMigrationGenerationLock(ctx, file); err == nil {
			lock := generationLock{file: file}
			current, checkErr := lock.current(root, path)
			err = checkErr
			if err == nil && current {
				return lock, nil
			}
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return generationLock{}, err
		}
	}
}

func openGenerationLock(root *os.Root, path string) (*os.File, error) {
	file, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if !errors.Is(err, os.ErrExist) {
		return file, err
	}
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return nil, fmt.Errorf("generation lock must be an empty regular file: %s", path)
	}
	return root.OpenFile(path, os.O_RDWR, 0)
}

func (lock *generationLock) current(root *os.Root, path string) (bool, error) {
	if lock.info == nil {
		info, err := lock.file.Stat()
		if err != nil {
			return false, err
		}
		lock.info = info
	}
	pathInfo, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !lock.info.Mode().IsRegular() || lock.info.Size() != 0 || !pathInfo.Mode().IsRegular() || pathInfo.Size() != 0 {
		return false, fmt.Errorf("generation lock must be an empty regular file: %s", path)
	}
	return os.SameFile(lock.info, pathInfo), nil
}

func waitMigrationGenerationLock(ctx context.Context, file *os.File) error {
	if locked, err := tryMigrationGenerationLock(file); err != nil || locked {
		return err
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if locked, err := tryMigrationGenerationLock(file); err != nil || locked {
				return err
			}
		}
	}
}
