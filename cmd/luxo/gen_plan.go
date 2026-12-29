package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/light-speak/luxo/pkg/codegen"
)

type generationPlan struct {
	modules   map[string]*codegen.GenerateResult
	files     []generationFile
	notices   []generationNotice
	lockInput []byte
}

type generationNotice struct {
	path string
	mark string
}

// Use the writer lock for preparation as well as publication. Stable IDs and
// stale output decisions must describe the same prior generation.
func executeGenerationPlan(ctx context.Context, prepare func(*generationPlan) error) error {
	return executeGenerationPlanWithOutput(ctx, os.Stdout, func(_ *os.Root, plan *generationPlan) error {
		return prepare(plan)
	})
}

func executeGenerationPlanWithOutput(ctx context.Context, output io.Writer, prepare func(*os.Root, *generationPlan) error) error {
	var plan generationPlan
	if err := withGenerationProject(ctx, func(root *os.Root) error {
		if err := prepare(root, &plan); err != nil {
			return err
		}
		if err := checkGenerationProject(root); err != nil {
			return err
		}
		return plan.publish(ctx, root)
	}); err != nil {
		return err
	}
	for _, notice := range plan.notices {
		writeGenerationNotice(output, notice)
	}
	return nil
}

func writeGenerationNotice(output io.Writer, notice generationNotice) {
	var storage [256]byte
	line := storage[:0]
	if size := len(notice.mark) + len(notice.path) + 4; size > len(storage) {
		line = make([]byte, 0, size)
	}
	line = append(line, ' ', ' ')
	line = append(line, notice.mark...)
	line = append(line, ' ')
	line = append(line, notice.path...)
	line = append(line, '\n')
	_, _ = output.Write(line)
}

// Planning uses cwd-relative paths; publication must use that same locked root.
// Its original name also anchors absolute project symlink resolution.
func checkGenerationProject(root *os.Root) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("generation project changed during preparation: %w", err)
		}
	}()
	current, err := os.Open(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, current.Close()) }()
	cwd, err := captureGenerationFileIdentity(current)
	if err != nil {
		return err
	}
	return checkGenerationRootIdentity(root, cwd)
}

func checkGenerationRootIdentity(root *os.Root, cwd generationFileIdentity) error {
	opened, err := root.Lstat(".")
	if err != nil {
		return err
	}
	named, err := os.Lstat(root.Name())
	if err != nil {
		return err
	}
	if !named.IsDir() || !sameGenerationFileIdentity(cwd, opened) || !os.SameFile(named, opened) {
		return errors.New("working directory no longer matches the opened project path")
	}
	return nil
}

// Skip only the initial append growth steps. Later batches keep append's
// ordinary capacity sequence instead of overgrowing the final plan.
func (p *generationPlan) reserveInitialWrites(count int) {
	if count == 0 {
		return
	}
	capacity := 1
	for capacity < count && capacity < 8 {
		capacity *= 2
	}
	if cap(p.files) == 0 {
		p.files = make([]generationFile, 0, capacity)
	}
	if cap(p.notices) == 0 {
		p.notices = make([]generationNotice, 0, capacity)
	}
}

func (p *generationPlan) write(path string, content []byte, action generationFileAction, errorContext, mark string) {
	p.addFile(generationFile{path: path, data: content, action: action, errorContext: errorContext}, mark)
}

func (p *generationPlan) writeGenerated(path string, content []byte, action generationFileAction, mark string) {
	p.addFile(generationFile{path: path, data: content, action: action, writeErrorPath: true}, mark)
}

func (p *generationPlan) addFile(file generationFile, mark string) {
	p.files = append(p.files, file)
	if mark != "" {
		p.notices = append(p.notices, generationNotice{file.path, mark})
	}
}

func (p *generationPlan) remove(path, errorContext, mark string) {
	p.write(path, nil, removeGeneratedFile, errorContext, mark)
}

// Check existing ancestors up front so generation reports the directory it
// cannot create, without creating any directories before publication.
func inspectGenerationDirectory(path string) (bool, error) {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return false, &os.PathError{Op: "mkdir", Path: current, Err: syscall.ENOTDIR}
			}
			return current == path, nil
		}
		if !os.IsNotExist(err) || current == filepath.Dir(current) {
			return false, err
		}
	}
}

const (
	generatedFileAdded   = "\033[32m+\033[0m"
	generatedFileRemoved = "\033[31m-\033[0m"
	generatedFileReady   = "\033[32m✓\033[0m"
)
