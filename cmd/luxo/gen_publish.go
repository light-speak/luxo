package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/pkg/codegen"
)

const (
	generationGuardPath       = ".luxo-gen.lock"
	generationGuardMarker     = "luxo generation guard v1\n"
	generationTransactionPath = ".luxo-gen-transaction"
	generationJournalName     = "journal.json"
	generationPreparedName    = "prepared"
	generationCommitName      = "committed"
	generationRollbackName    = "rolled-back"
	generationOwnerName       = "owner"
	generationInstallName     = "install"
	generationPendingLinkName = "pending-stage-link"
	legacyGenerationFormat    = 2
	generationFormat          = 3
	rawGenerationPathFormat   = 4
	generationPhaseMarker     = "1\n"
)

var errGenerationParentChanged = errors.New("generation parent is not a real directory")

type generationFileAction uint8

type generationPublicationScope string

const (
	replaceGeneratedFile generationFileAction = iota
	createGeneratedFile
	removeGeneratedFile
)

type generationFile struct {
	path           string
	data           []byte
	action         generationFileAction
	writeErrorPath bool
	errorContext   string
}

type generationEntry struct {
	Path           string
	Destination    string
	Action         generationFileAction
	writeErrorPath bool
	Stage          string
	Backup         string
	errorContext   string

	// Derived path text only; never persist it or cache filesystem metadata.
	stageRecordPath  string
	backupRecordPath string
}

type generationDirectory struct {
	Path    string
	Witness string
}

type generationJournal struct {
	Format        int
	Scope         generationPublicationScope `json:",omitempty"`
	Entries       []generationEntry
	Directories   []generationDirectory
	transaction   *generationTransaction
	unchangedLock *unchangedGenerationLock
	retained      []retainedGenerationOutput
}

func withGenerationPublication(ctx context.Context, generate func() error) error {
	return withGenerationProject(ctx, func(*os.Root) error { return generate() })
}

func withGenerationProject(ctx context.Context, generate func(*os.Root) error) (err error) {
	root, err := openGenerationRoot()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	guard, err := acquireGenerationGuard(ctx, root)
	if err != nil {
		return fmt.Errorf("lock generation project: %w", err)
	}
	defer func() {
		current, checkErr := generationGuardCurrent(root, guard)
		if current && checkErr == nil {
			checkErr = root.Remove(generationGuardPath)
		}
		err = errors.Join(err, checkErr, guard.Close())
	}()
	if err := restoreGenerationPublication(root); err != nil {
		return fmt.Errorf("recover generation publication: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return generate(root)
}

func acquireGenerationGuard(ctx context.Context, root *os.Root) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		guard, retry, err := openGenerationGuard(root)
		if retry {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err = waitMigrationGenerationLock(ctx, guard); err == nil {
			var current bool
			current, err = generationGuardCurrent(root, guard)
			if current && err == nil {
				return guard, nil
			}
		}
		if err = errors.Join(err, guard.Close()); err != nil {
			return nil, err
		}
	}
}

func openGenerationGuard(root *os.Root) (guard *os.File, retry bool, err error) {
	info, err := root.Lstat(generationGuardPath)
	if errors.Is(err, os.ErrNotExist) {
		if err := publishGenerationGuard(root); err != nil {
			return nil, false, err
		}
		info, err = root.Lstat(generationGuardPath)
	}
	if err == nil {
		if !isGenerationGuardCandidate(info) {
			return nil, false, invalidGenerationGuard()
		}
		guard, err = root.OpenFile(generationGuardPath, os.O_RDWR, 0)
	}
	// A concurrent publisher can remove the guard between lookup and open.
	return guard, errors.Is(err, os.ErrNotExist), err
}

func publishGenerationGuard(root *os.Root) error {
	staged, err := filepublish.Stage(root, ".", []byte(generationGuardMarker), 0600, false)
	if err != nil {
		return err
	}
	err = filepublish.LinkNew(root, staged, generationGuardPath)
	if errors.Is(err, os.ErrExist) {
		err = nil
	}
	return errors.Join(err, root.Remove(staged))
}

func generationGuardCurrent(root *os.Root, guard *os.File) (bool, error) {
	held, heldCandidate, err := captureGenerationGuardMetadata(guard)
	if err != nil {
		return false, err
	}
	listed, err := generationPathInfo(root, generationGuardPath)
	if listed == nil || err != nil {
		return false, err
	}
	if !sameGenerationFileIdentity(held, listed) {
		return false, nil
	}
	if !heldCandidate || !isGenerationGuardCandidate(listed) {
		return false, invalidGenerationGuard()
	}
	var marker [len(generationGuardMarker) + 1]byte
	n, err := guard.ReadAt(marker[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if n != len(generationGuardMarker) || string(marker[:n]) != generationGuardMarker {
		return false, invalidGenerationGuard()
	}
	return true, nil
}

func isGenerationGuardCandidate(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() == int64(len(generationGuardMarker))
}

func invalidGenerationGuard() error {
	return fmt.Errorf("%s has no valid Luxo generation guard marker", generationGuardPath)
}

// publishGeneratedFiles must only be called while holding the project generation guard.
func publishGeneratedFiles(ctx context.Context, operations []generationFile) (err error) {
	root, err := openGenerationRoot()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return publishGeneratedFilesAtRoot(ctx, root, operations)
}

func publishGeneratedFilesAtRoot(ctx context.Context, root *os.Root, operations []generationFile) error {
	return (&generationPlan{files: operations}).publish(ctx, root)
}

func (p *generationPlan) publish(ctx context.Context, root *os.Root) error {
	for batch := true; ; batch = false {
		var local [8]plannedGenerationFile
		plan, err := p.inspectOutputs(ctx, root, local[:0])
		if err != nil {
			return err
		}
		if retained, err := retainCurrentGenerationOutputs(ctx, root, p.files, plan); retained || err != nil {
			return err
		}
		journal, err, retry := prepareInspectedGenerationAttempt(ctx, root, p.files, plan, "", nil, batch)
		if batch && retry {
			continue
		}
		if err != nil {
			return err
		}
		applier := generationEntryApplier{lockInput: p.lockInput}
		return commitGenerationPublication(ctx, root, journal, applier.apply)
	}
}

func (p *generationPlan) inspectOutputs(ctx context.Context, root *os.Root, storage []plannedGenerationFile) ([]plannedGenerationFile, error) {
	outputs, err := inspectGenerationOperations(ctx, root, p.files, storage, "")
	if err != nil || p.lockInput == nil || len(p.lockInput) != 0 {
		return outputs, err
	}
	// A first generation has no prior schema or generated code to overwrite
	// or retire. Inspect the same destinations the publication will touch.
	for _, output := range outputs {
		if output.previous == nil {
			continue
		}
		op := p.files[output.operationIndex]
		if op.path == "luxo.lock" {
			return nil, errors.New("luxo.lock appeared during generation; rerun luxo gen")
		}
		if op.path == "luxo.schema.json" || strings.HasSuffix(op.path, ".gen.go") {
			return nil, fmt.Errorf("luxo.lock is missing but %s exists; restore the project's lock before generating / 请先恢复项目原有的 luxo.lock", op.path)
		}
	}
	return outputs, nil
}

func prepareGenerationPublication(ctx context.Context, root *os.Root, operations []generationFile) (generationJournal, error) {
	return prepareScopedGenerationPublication(ctx, root, operations, "", nil)
}

func prepareScopedGenerationPublication(ctx context.Context, root *os.Root, operations []generationFile, scope generationPublicationScope, revalidate generationPublicationCheck) (generationJournal, error) {
	journal, err, retry := prepareGenerationAttempt(ctx, root, operations, scope, revalidate, true)
	if retry {
		journal, err, _ = prepareGenerationAttempt(ctx, root, operations, scope, revalidate, false)
	}
	return journal, err
}

func prepareGenerationAttempt(ctx context.Context, root *os.Root, operations []generationFile, scope generationPublicationScope, revalidate generationPublicationCheck, allowBatches bool) (journal generationJournal, err error, retry bool) {
	var local [8]plannedGenerationFile
	plan, err := inspectGenerationOperations(ctx, root, operations, local[:0], scope)
	if err != nil {
		return journal, err, false
	}
	return prepareInspectedGenerationAttempt(ctx, root, operations, plan, scope, revalidate, allowBatches)
}

func prepareInspectedGenerationAttempt(ctx context.Context, root *os.Root, operations []generationFile, plan []plannedGenerationFile, scope generationPublicationScope, revalidate generationPublicationCheck, allowBatches bool) (journal generationJournal, err error, retry bool) {
	if err := ctx.Err(); err != nil {
		return journal, err, false
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		return journal, err, false
	}
	transaction.scope = scope
	transaction.revalidate = revalidate
	defer func() {
		if err != nil {
			restoreErr := restoreGenerationPublication(root)
			retry = retry && restoreErr == nil
			err = errors.Join(err, restoreErr)
		}
	}()
	var storage generationReplacementBatch
	var replacements *generationReplacementBatch
	if runtime.GOOS == "linux" && allowBatches && enoughGenerationReplacements(operations, plan) {
		replacements = &storage
	}
	var witnessStorage generationDirectoryWitnessBatch
	var witnesses *generationDirectoryWitnessBatch
	if runtime.GOOS == "linux" && allowBatches && scope == "" {
		witnesses = &witnessStorage
	}
	var localWrites [8]plannedGenerationWrite
	journal, writes, err := stageGenerationPlan(ctx, root, transaction, operations, plan, localWrites[:0], replacements, witnesses)
	if err != nil {
		// A discarded preparation has not published an output. Reinspect
		// everything, then retry with one staged descriptor at a time.
		batchInterrupted := replacements != nil || witnesses != nil && witnesses.interrupted
		return journal, err, batchInterrupted && generationDescriptorPressure(err)
	}
	batchSize := generationNewFileBatchSize
	if !allowBatches {
		batchSize = 1
	}
	err, retry = stageNewGenerationFiles(ctx, root, journal, writes, batchSize)
	return journal, err, retry
}

func generationDescriptorPressure(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !generationDescriptorPressure(cause) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return generationDescriptorPressure(cause)
	}
	return errors.Is(err, syscall.EMFILE)
}

type plannedGenerationFile struct {
	operationIndex int
	destination    string
	previous       os.FileInfo
}

// Inspect every output before creating the journal or staging any files.
func inspectGenerationOperations(ctx context.Context, root *os.Root, operations []generationFile, plan []plannedGenerationFile, scope generationPublicationScope) ([]plannedGenerationFile, error) {
	paths := make(map[string]bool, len(operations))
	destinations := make(map[string]bool, len(operations))
	for index, operation := range operations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := operation.path
		if !scope.allows(path, operation.action) || paths[path] {
			return nil, fmt.Errorf("invalid or duplicate generation operation for %q", path)
		}
		paths[path] = true
		destination, previous, err := scope.destination(root, operation)
		if err != nil {
			return nil, operation.failureContext().wrap(err)
		}
		if operation.action == createGeneratedFile && previous != nil || operation.action == removeGeneratedFile && previous == nil {
			continue
		}
		if destinations[destination] {
			return nil, fmt.Errorf("duplicate generation destination %q", destination)
		}
		destinations[destination] = true
		if previous != nil {
			if slices.ContainsFunc(plan, func(old plannedGenerationFile) bool { return sameGenerationPath(previous, old.previous) }) {
				return nil, fmt.Errorf("generation destination %q aliases an existing destination", destination)
			}
			if !previous.Mode().IsRegular() {
				return nil, operation.failureContext().wrap(errors.New("generation destination is not a regular file"))
			}
		}
		if operation.action == removeGeneratedFile {
			if err := checkStaleOutputMarker(root, destination, previous); err != nil {
				return nil, operation.failureContext().wrap(err)
			}
		}
		plan = append(plan, plannedGenerationFile{operationIndex: index, destination: destination, previous: previous})
	}
	return plan, nil
}

func checkStaleOutputMarker(root *os.Root, path string, observed os.FileInfo) error {
	file, _, err := filepublish.OpenExistingReadOnly(root, path, observed)
	if err != nil {
		return err
	}
	marked, err := readGeneratedFileMarker(file)
	if err == nil && !marked {
		return errors.New("stale output is no longer marked as generated")
	}
	return err
}

// The inspected plan already excludes resolver creates and stale removals
// that cannot mutate the project. A single actionable change must still use
// the full publication transaction. Inspect every size before reading any file.
func retainCurrentGenerationOutputs(ctx context.Context, root *os.Root, operations []generationFile, plan []plannedGenerationFile) (bool, error) {
	if len(plan) == 0 {
		return false, nil
	}
	for _, output := range plan {
		operation := operations[output.operationIndex]
		if operation.action != replaceGeneratedFile || output.previous == nil || output.previous.Size() != int64(len(operation.data)) {
			return false, nil
		}
	}
	for _, output := range plan {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		operation := operations[output.operationIndex]
		same, err := compareGenerationFileContents(root, output.destination, output.previous, operation.data)
		if err != nil {
			return false, operation.failureContext().wrap(err)
		}
		if !same {
			return false, nil
		}
	}
	if err := syncRetainedGenerationOutputs(ctx, root, operations, plan); err != nil {
		return false, err
	}
	for _, output := range plan {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		operation := operations[output.operationIndex]
		if err := revalidateRetainedGenerationOutput(root, operation, output); err != nil {
			return false, operation.failureContext().wrap(err)
		}
	}
	return true, ctx.Err()
}

func syncRetainedGenerationOutputs(ctx context.Context, root *os.Root, operations []generationFile, plan []plannedGenerationFile) error {
	parents := make(map[string]struct{})
	for _, output := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		operation := operations[output.operationIndex]
		if err := syncRetainedGenerationOutput(root, operation, output); err != nil {
			return operation.failureContext().wrap(err)
		}
		parents[filepath.Dir(output.destination)] = struct{}{}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return syncGenerationDirectories(root, parents, syncGenerationDirectory)
}

var errGenerationRetainedOutputChanged = errors.New("generation output changed during publication")

func syncRetainedGenerationOutput(root *os.Root, operation generationFile, output plannedGenerationFile) error {
	entry := generationEntry{Path: operation.path, Destination: output.destination, Action: operation.action}
	destination, err := checkedGenerationDestination(root, entry)
	if err != nil {
		return err
	}
	return filepublish.SyncObservedFile(root, destination, output.previous, errGenerationRetainedOutputChanged)
}

func revalidateRetainedGenerationOutput(root *os.Root, operation generationFile, output plannedGenerationFile) error {
	entry := generationEntry{Path: operation.path, Destination: output.destination, Action: operation.action}
	destination, err := checkedGenerationDestination(root, entry)
	if err != nil {
		return err
	}
	same, err := retainedGenerationContentsEqual(root, destination, output.previous, operation.data)
	if err == nil && !same {
		return errGenerationRetainedOutputChanged
	}
	return err
}

func retainedGenerationContentsEqual(root *os.Root, destination string, expected os.FileInfo, data []byte) (bool, error) {
	current, err := retainedGenerationPathInfo(root, destination, expected)
	if err != nil || !sameGenerationOutputObservation(expected, current) {
		return false, err
	}
	return compareGenerationFileContents(root, destination, current, data)
}

func sameGenerationOutputObservation(previous, current os.FileInfo) bool {
	return current != nil && os.SameFile(previous, current) &&
		previous.Size() == current.Size() && previous.Mode() == current.Mode() &&
		previous.ModTime().Equal(current.ModTime())
}

type plannedGenerationWrite struct {
	entryIndex int
	data       []byte
}

type unchangedGenerationLock struct {
	operation   generationFile
	destination string
	previous    os.FileInfo
}

type retainedGenerationOutput struct {
	operation generationFile
	planned   plannedGenerationFile
}

func observeUnchangedGenerationLock(root *os.Root, operation generationFile, planned plannedGenerationFile) (*unchangedGenerationLock, error) {
	if planned.previous == nil || operation.action != replaceGeneratedFile {
		return nil, nil
	}
	same, err := filepublish.ObservedContentsEqual(root, planned.destination, planned.previous, operation.data)
	if err != nil || !same {
		return nil, err
	}
	return syncUnchangedGenerationLock(root, operation, planned)
}

func syncUnchangedGenerationLock(root *os.Root, operation generationFile, planned plannedGenerationFile) (*unchangedGenerationLock, error) {
	// The journal does not publish this lock. Confirm the retained inode is
	// durable before committing the generated outputs that depend on it.
	if err := filepublish.SyncObservedFile(root, planned.destination, planned.previous, errGenerationRetainedOutputChanged); err != nil {
		return nil, err
	}
	return &unchangedGenerationLock{operation: operation, destination: planned.destination, previous: planned.previous}, nil
}

func (lock *unchangedGenerationLock) revalidate(root *os.Root) error {
	entry := generationEntry{Path: lock.operation.path, Destination: lock.destination, Action: lock.operation.action}
	destination, err := checkedGenerationDestination(root, entry)
	if err != nil {
		return err
	}
	same, err := retainedGenerationContentsEqual(root, destination, lock.previous, lock.operation.data)
	if err != nil {
		return err
	}
	if !same {
		return errors.New("unchanged lock file changed during generation")
	}
	return nil
}

const generationSpecialModeBits = os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// A change to either schema artifact must still republish the complete set.
// Retain matching outputs only when both artifacts already match the plan.
func generationPlanKeepsSchemaContract(ctx context.Context, root *os.Root, operations []generationFile, plan []plannedGenerationFile) (bool, error) {
	var schemaArtifacts [2]*plannedGenerationFile
	for i := range plan {
		planned := &plan[i]
		switch operations[planned.operationIndex].path {
		case "luxo.schema.json":
			schemaArtifacts[0] = planned
		case "luxo.lock":
			schemaArtifacts[1] = planned
		}
	}
	for _, planned := range schemaArtifacts {
		if planned == nil || planned.previous == nil || planned.previous.Mode()&generationSpecialModeBits != 0 ||
			planned.previous.Size() != int64(len(operations[planned.operationIndex].data)) {
			return false, nil
		}
	}
	for _, planned := range schemaArtifacts {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		operation := operations[planned.operationIndex]
		same, err := filepublish.ObservedContentsEqual(root, planned.destination, planned.previous, operation.data)
		if err != nil {
			return false, operation.failureContext().wrap(err)
		}
		if !same {
			return false, nil
		}
	}
	return true, nil
}

func retainGenerationPlanOutput(root *os.Root, journal *generationJournal, operation generationFile, planned plannedGenerationFile, retainMatching bool) (bool, error) {
	if operation.path == "luxo.lock" {
		var lock *unchangedGenerationLock
		var err error
		if retainMatching {
			lock, err = syncUnchangedGenerationLock(root, operation, planned)
		} else {
			lock, err = observeUnchangedGenerationLock(root, operation, planned)
		}
		journal.unchangedLock = lock
		return lock != nil, err
	}
	// A replacement write can change these bits. Keep that path for files
	// whose mode has special permissions.
	if !retainMatching || operation.action != replaceGeneratedFile || planned.previous == nil || planned.previous.Mode()&generationSpecialModeBits != 0 {
		return false, nil
	}
	// The schema was already compared with the lock. Both still go through
	// fresh write-access and final content checks before the commit marker.
	if operation.path != "luxo.schema.json" {
		same, err := compareGenerationFileContents(root, planned.destination, planned.previous, operation.data)
		if err != nil || !same {
			return false, err
		}
	}
	if err := syncRetainedGenerationOutput(root, operation, planned); err != nil {
		return false, err
	}
	// The transaction will not modify this file, so recovery needs no entry
	// for it. Keep the observation for the final check before commit.
	journal.retained = append(journal.retained, retainedGenerationOutput{operation: operation, planned: planned})
	return true, nil
}

func stageGenerationPlan(ctx context.Context, root *os.Root, transaction *generationTransaction, operations []generationFile, plan []plannedGenerationFile, writes []plannedGenerationWrite, replacements *generationReplacementBatch, witnesses *generationDirectoryWitnessBatch) (_ generationJournal, _ []plannedGenerationWrite, err error) {
	journal := generationJournal{Format: generationFormat, Scope: transaction.scope, transaction: transaction}
	if err := transaction.checkDirectory(root); err != nil {
		return journal, nil, err
	}
	retainMatching, err := generationPlanKeepsSchemaContract(ctx, root, operations, plan)
	if err != nil {
		return journal, nil, err
	}
	if replacements != nil {
		defer func() { err = errors.Join(replacements.confirm(), err) }()
	}
	if witnesses != nil {
		defer func() {
			witnesses.interrupted = err != nil && witnesses.count != 0
			if confirmErr := witnesses.confirm(); confirmErr != nil {
				err = errors.Join(confirmErr, err)
			}
		}()
	}
	if len(plan) > 0 {
		journal.Entries = make([]generationEntry, 0, len(plan))
	}
	directories := make(map[string]bool)
	var lockEntry generationEntry
	var lockData []byte
	for index, planned := range plan {
		if err := ctx.Err(); err != nil {
			return journal, nil, err
		}
		operation := operations[planned.operationIndex]
		path, destination := operation.path, planned.destination
		retained, err := retainGenerationPlanOutput(root, &journal, operation, planned, retainMatching)
		if err != nil {
			return journal, nil, operation.failureContext().wrap(err)
		}
		if retained {
			continue
		}
		entry, err := stageGenerationEntry(root, transaction, operation, destination, planned.previous, index, replacements)
		if err != nil {
			return journal, nil, operation.failureContext().wrap(err)
		}
		if replacements != nil && replacements.full() {
			if err := replacements.confirm(); err != nil {
				return journal, nil, err
			}
		}
		if err := planGenerationDirectories(root, &journal, filepath.Dir(destination), directories, operation, witnesses); err != nil {
			return journal, nil, err
		}
		if path == "luxo.lock" {
			lockEntry, lockData = entry, operation.data
			continue
		}
		writes = appendGenerationWrite(writes, len(journal.Entries), entry, operation.data)
		journal.Entries = append(journal.Entries, entry)
	}
	if err := confirmPrivateGenerationStages(replacements, witnesses); err != nil {
		return journal, nil, err
	}
	if lockEntry.Path != "" {
		writes = appendGenerationWrite(writes, len(journal.Entries), lockEntry, lockData)
		journal.Entries = append(journal.Entries, lockEntry)
	}
	if journal.Scope == composePublicationScope {
		if err := validateGenerationJournal(journal); err != nil {
			return journal, nil, err
		}
	}
	var scratch [256]byte
	data, err := marshalGenerationJournal(journal, scratch[:0])
	if err != nil {
		return journal, nil, err
	}
	if err := transaction.checkDirectory(root); err != nil {
		return journal, nil, err
	}
	if err := saveGenerationRecord(root, transaction, generationJournalName, data); err != nil {
		return journal, nil, err
	}
	return journal, writes, syncGenerationDirectory(root, ".")
}

func confirmPrivateGenerationStages(replacements *generationReplacementBatch, witnesses *generationDirectoryWitnessBatch) error {
	if replacements != nil {
		if err := replacements.confirm(); err != nil {
			return err
		}
	}
	if witnesses != nil {
		return witnesses.confirm()
	}
	return nil
}

func appendGenerationWrite(writes []plannedGenerationWrite, index int, entry generationEntry, data []byte) []plannedGenerationWrite {
	if entry.Stage != "" && entry.Backup == "" {
		return append(writes, plannedGenerationWrite{entryIndex: index, data: data})
	}
	return writes
}

func stageGenerationEntry(root *os.Root, transaction *generationTransaction, operation generationFile, destination string, previous os.FileInfo, index int, replacements *generationReplacementBatch) (generationEntry, error) {
	entry := generationEntry{
		Path: operation.path, Destination: destination, Action: operation.action,
		errorContext: operation.errorContext, writeErrorPath: operation.writeErrorPath,
	}
	if previous == nil {
		entry.stageRecordPath = filepublish.StagingPath(transaction.path)
		entry.Stage = filepath.Base(entry.stageRecordPath)
		return entry, nil
	}
	entry.Backup = fmt.Sprintf("old-%d", index)
	entry.backupRecordPath = transaction.record(entry.Backup)
	backup := entry.backupRecordPath
	if err := filepublish.LinkNew(root, destination, backup); err != nil {
		return entry, err
	}
	anchored, err := generationAnchorAt(root, backup, entry.Backup)
	if err != nil {
		return entry, fmt.Errorf("observe generation backup: %w", err)
	}
	if !sameGenerationPath(anchored, previous) {
		return entry, fmt.Errorf("generation destination changed while backing up")
	}
	if operation.action == removeGeneratedFile {
		return entry, nil
	}
	staged, err := stageGenerationData(root, transaction, operation, destination, previous, replacements)
	if err == nil {
		entry.Stage = filepath.Base(staged)
		entry.stageRecordPath = staged
	}
	return entry, err
}

func stageGenerationData(root *os.Root, transaction *generationTransaction, operation generationFile, destination string, previous os.FileInfo, replacements *generationReplacementBatch) (string, error) {
	if replacements == nil {
		return filepublish.StageObservedReplacement(root, transaction.path, destination, operation.data, previous)
	}
	staged, file, err := filepublish.WriteObservedReplacementStage(root, transaction.path, destination, operation.data, previous)
	if err == nil {
		replacements.add(file, operation)
	}
	return staged, err
}

const generationReplacementBatchSize = 4

type generationReplacementBatch struct {
	files [generationReplacementBatchSize]pendingGenerationReplacement
	count int
}

type pendingGenerationReplacement struct {
	file    *os.File
	context generationErrorContext
}

func enoughGenerationReplacements(operations []generationFile, plan []plannedGenerationFile) bool {
	const minimum = 2 * generationReplacementBatchSize
	if len(plan) < minimum {
		return false
	}
	count := 0
	for _, entry := range plan {
		if entry.previous != nil && operations[entry.operationIndex].action == replaceGeneratedFile {
			count++
			if count == minimum {
				return true
			}
		}
	}
	return false
}

func (b *generationReplacementBatch) add(file *os.File, operation generationFile) {
	b.files[b.count] = pendingGenerationReplacement{file: file, context: operation.failureContext()}
	b.count++
}

func (b *generationReplacementBatch) full() bool {
	return b.count == len(b.files)
}

// Stages remain private until the journal is prepared. Each file needs its
// own successful Sync, but ext4 can group writes issued before the first Sync.
func (b *generationReplacementBatch) confirm() (err error) {
	for i, stage := range b.files[:b.count] {
		var syncErr error
		if err == nil {
			syncErr = stage.file.Sync()
		}
		if confirmErr := errors.Join(syncErr, stage.file.Close()); confirmErr != nil {
			err = errors.Join(err, stage.context.wrap(confirmErr))
		}
		b.files[i] = pendingGenerationReplacement{}
	}
	b.count = 0
	return err
}

const generationNewFileBatchSize = 16

func stageNewGenerationFiles(ctx context.Context, root *os.Root, journal generationJournal, writes []plannedGenerationWrite, batchSize int) (error, bool) {
	parents := make(map[string]struct{})
	for _, directory := range journal.Directories {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		if err := createGenerationDirectory(root, journal.transaction, directory); err != nil {
			return err, false
		}
		parents[filepath.Dir(directory.Path)] = struct{}{}
	}
	// Each directory's witness is already synced. Flush each parent once
	// before staging files under any of the new directory names.
	if err := syncGenerationDirectories(root, parents, syncGenerationDirectory); err != nil {
		return err, false
	}
	clear(parents)
	// Bound open descriptors independently of the number of generated files.
	var storage [generationNewFileBatchSize]newGenerationStage
	pending := storage[:0:batchSize]
	for _, planned := range writes {
		entry := journal.Entries[planned.entryIndex]
		pending = append(pending, newGenerationStage{entry: entry, data: planned.data})
		if len(pending) == cap(pending) {
			if err, retry := stageNewGenerationBatch(ctx, root, journal.transaction, pending); err != nil {
				return err, retry
			}
			pending = pending[:0]
		}
		parents[filepath.Dir(entry.Destination)] = struct{}{}
	}
	if len(pending) != 0 {
		if err, retry := stageNewGenerationBatch(ctx, root, journal.transaction, pending); err != nil {
			return err, retry
		}
	}
	// All contents and ownership anchors are synced. Flush each staging
	// parent before declaring the complete set ready for publication.
	if err := syncGenerationDirectories(root, parents, syncGenerationDirectory); err != nil {
		return err, false
	}
	if check := journal.transaction.revalidate; check != nil {
		if err := check(ctx, generationBeforePrepare, journal); err != nil {
			return err, false
		}
	}
	return saveGenerationRecord(root, journal.transaction, generationPreparedName, []byte(generationPhaseMarker)), false
}

type newGenerationStage struct {
	entry generationEntry
	data  []byte
	file  *os.File
}

type generationStageLinks struct {
	records generationStageDirectory
	pending string
}

func (links *generationStageLinks) close() error {
	if links.records == nil {
		return nil
	}
	err := links.records.Close()
	links.records = nil
	return err
}

func stageNewGenerationBatch(ctx context.Context, root *os.Root, transaction *generationTransaction, batch []newGenerationStage) (err error, retry bool) {
	records, err := transaction.openStageDirectory(root)
	if err != nil {
		return err, false
	}
	links := generationStageLinks{records: records, pending: transaction.record(generationPendingLinkName)}
	defer func() {
		for i := range batch {
			if file := batch[i].file; file != nil {
				if closeErr := file.Close(); closeErr != nil {
					err = errors.Join(err, closeErr)
					retry = false
				}
				batch[i].file = nil
			}
		}
		if closeErr := links.close(); closeErr != nil {
			err = errors.Join(err, closeErr)
			retry = false
		}
	}()
	for i := range batch {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		entry := batch[i].entry
		file, clean, err := openNewGenerationStage(root, &links, transaction.scope, entry)
		if err != nil {
			// Retrying one file at a time can only free descriptors if this
			// batch was holding earlier files. The failed stage must be gone.
			return entry.failureContext().wrap(err), i > 0 && clean && generationDescriptorPressure(err)
		}
		batch[i].file = file
	}
	// Persist every ownership anchor in this batch before writing any of
	// its file contents. Keep the original handles for inherited permissions.
	if err := syncGenerationDirectory(root, transaction.path); err != nil {
		return err, false
	}
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		if err := writeNewGenerationData(item.file, item.data); err != nil {
			return item.entry.failureContext().wrap(err), false
		}
	}
	return nil, false
}

func writeNewGenerationData(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

func openNewGenerationStage(root *os.Root, links *generationStageLinks, scope generationPublicationScope, entry generationEntry) (_ *os.File, clean bool, err error) {
	if _, err := checkedGenerationDestination(root, entry); err != nil {
		return nil, true, err
	}
	path := filepath.Join(filepath.Dir(entry.Destination), entry.Stage)
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, scope.creationMode(entry.Path))
	if err != nil {
		return nil, true, err
	}
	var owned generationFileIdentity
	observed := false
	matches := func(info os.FileInfo) bool { return sameGenerationFileIdentity(owned, info) }
	defer func() {
		if err == nil {
			return
		}
		// Return the batch's private descriptor before inspecting the failed
		// stage, which may require a descriptor to traverse its parents.
		linksCloseErr := links.close()
		var removed bool
		var cleanupErr error
		if observed {
			// Keep the original inode pinned while deciding which path is ours.
			removed, cleanupErr = removeGenerationStageMatching(root, path, matches)
		}
		closeErr := file.Close()
		if removed {
			cleanupErr = syncGenerationDirectory(root, filepath.Dir(path))
		}
		err = errors.Join(err, linksCloseErr, closeErr, cleanupErr)
		clean = removed && linksCloseErr == nil && closeErr == nil && cleanupErr == nil
	}()
	owned, err = captureGenerationFileIdentity(file)
	if err != nil {
		return nil, false, err
	}
	observed = true
	if err := anchorNewGenerationFileAt(root, links.records, links.pending, path, entry.Stage, owned); err != nil {
		return nil, false, err
	}
	return file, false, nil
}

func generationStagePathMatchesWithFileInfo(root *os.Root, path string, owned generationFileIdentity) (bool, error) {
	listed, err := generationPathInfo(root, path)
	return err == nil && sameGenerationFileIdentity(owned, listed), err
}

func anchorNewGenerationFileAt(root *os.Root, records generationStageDirectory, pending, path, name string, owned generationFileIdentity) error {
	if !validGenerationAnchor(name, ".luxo-stage-") {
		return fmt.Errorf("invalid new generation stage anchor %q", name)
	}
	matches, err := generationStagePathMatches(root, path, owned)
	if err != nil {
		return fmt.Errorf("observe new generation stage while opening: %w", err)
	}
	if !matches {
		return fmt.Errorf("new generation stage changed while opening")
	}
	if err := filepublish.LinkNew(root, path, pending); err != nil {
		return err
	}
	return promoteGenerationStage(records, name, owned)
}

type generationDirectoryWitnessBatch struct {
	files       [8]pendingGenerationDirectoryWitness
	count       int
	interrupted bool
}

type pendingGenerationDirectoryWitness struct {
	file    *os.File
	context generationErrorContext
}

func (b *generationDirectoryWitnessBatch) stage(root *os.Root, private string, operation generationFile) (string, error) {
	if b == nil {
		path, err := filepublish.Stage(root, private, nil, 0600, false)
		if err != nil {
			return "", operation.failureContext().wrap(err)
		}
		return path, nil
	}
	path, file, err := filepublish.WritePrivateStage(root, private, nil, 0600)
	if err != nil {
		return "", operation.failureContext().wrap(err)
	}
	b.files[b.count] = pendingGenerationDirectoryWitness{file: file, context: operation.failureContext()}
	b.count++
	if b.count == len(b.files) {
		if err := b.confirm(); err != nil {
			return "", err
		}
	}
	return path, nil
}

// Creation of private witnesses can share a filesystem transaction. Confirm
// each inode independently before persisting a journal that refers to it.
func (b *generationDirectoryWitnessBatch) confirm() (err error) {
	for i, witness := range b.files[:b.count] {
		syncErr := witness.file.Sync()
		if confirmErr := errors.Join(syncErr, witness.file.Close()); confirmErr != nil {
			err = errors.Join(err, witness.context.wrap(confirmErr))
		}
		b.files[i] = pendingGenerationDirectoryWitness{}
	}
	b.count = 0
	return err
}

func planGenerationDirectories(root *os.Root, journal *generationJournal, path string, planned map[string]bool, operation generationFile, witnesses *generationDirectoryWitnessBatch) error {
	if path == "." || planned[path] {
		return nil
	}
	if err := planGenerationDirectories(root, journal, filepath.Dir(path), planned, operation, witnesses); err != nil {
		return err
	}
	info, err := generationPathInfo(root, path)
	if err != nil {
		return operation.failureContext().wrap(err)
	}
	if info == nil {
		staged, err := witnesses.stage(root, journal.transaction.path, operation)
		if err != nil {
			return err
		}
		journal.Directories = append(journal.Directories, generationDirectory{Path: path, Witness: filepath.Base(staged)})
	} else if !info.IsDir() {
		return operation.failureContext().wrap(&os.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR})
	}
	planned[path] = true
	return nil
}

func commitGenerationPublication(ctx context.Context, root *os.Root, journal generationJournal, apply func(*os.Root, *generationTransaction, generationEntry) error) error {
	check := journal.transaction.revalidate
	if check != nil {
		if err := check(ctx, generationBeforeApply, journal); err != nil {
			return errors.Join(err, restoreGenerationPublication(root))
		}
	}
	if err := applyGenerationPublication(ctx, root, journal, apply); err != nil {
		return errors.Join(err, restoreGenerationPublication(root))
	}
	if len(journal.retained) != 0 {
		if err := revalidateRetainedPlanOutputs(ctx, root, journal.retained); err != nil {
			return errors.Join(err, restoreGenerationPublication(root))
		}
	}
	if lock := journal.unchangedLock; lock != nil {
		if err := lock.revalidate(root); err != nil {
			return errors.Join(lock.operation.failureContext().wrap(err), restoreGenerationPublication(root))
		}
	}
	if check != nil {
		if err := check(ctx, generationBeforeCommit, journal); err != nil {
			return errors.Join(err, restoreGenerationPublication(root))
		}
	}
	if err := installGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		return errors.Join(err, restoreGenerationPublication(root))
	}
	return finishCommittedGeneration(root, journal)
}

func revalidateRetainedPlanOutputs(ctx context.Context, root *os.Root, retained []retainedGenerationOutput) error {
	for _, output := range retained {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := revalidateRetainedGenerationOutput(root, output.operation, output.planned); err != nil {
			return output.operation.failureContext().wrap(err)
		}
	}
	return ctx.Err()
}

func finishCommittedGeneration(root *os.Root, journal generationJournal) error {
	if err := syncGenerationDirectory(root, journal.transaction.path); err != nil {
		return fmt.Errorf("generation commit confirmation pending: %w", err)
	}
	if err := finishGenerationPublication(root, journal, false); err != nil {
		return fmt.Errorf("generation committed; cleanup pending: %w", err)
	}
	return nil
}

func applyGenerationPublication(ctx context.Context, root *os.Root, journal generationJournal, apply func(*os.Root, *generationTransaction, generationEntry) error) error {
	parents := make(map[string]struct{})
	for _, entry := range journal.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := apply(root, journal.transaction, entry); err != nil {
			return entry.failureContext().wrap(err)
		}
		parents[filepath.Dir(entry.Destination)] = struct{}{}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if lock := journal.unchangedLock; lock != nil {
		parents[filepath.Dir(lock.destination)] = struct{}{}
	}
	for _, output := range journal.retained {
		parents[filepath.Dir(output.planned.destination)] = struct{}{}
	}
	// Before the commit marker, the durable journal owns rollback. Only
	// after every output parent is synced can the new set be committed.
	return syncGenerationDirectories(root, parents, syncGenerationDirectory)
}

// One synchronous commit owns this applier. Only derived path text is reused;
// every destination, anchor and permission observation still runs per entry.
type generationEntryApplier struct {
	transactionPath string
	installPath     string
	lockInput       []byte
}

// Compare the hard-linked original just before the final identity check.
// Another writer may have changed the lock while we generated the service.
func checkLockInput(root *os.Root, transaction *generationTransaction, entry generationEntry, input []byte) error {
	if entry.Backup == "" && len(input) == 0 {
		return nil
	}
	if entry.Backup != "" && len(input) != 0 {
		path := generationRecordPath(transaction, entry.Backup, entry.backupRecordPath)
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		same, err := filepublish.ReadObservedContentsEqual(root, path, info, input)
		if err != nil || same {
			return err
		}
	}
	return errors.New("luxo.lock changed during generation; rerun luxo gen")
}

func (applier *generationEntryApplier) installRecord(transaction *generationTransaction) string {
	if applier.installPath == "" || applier.transactionPath != transaction.path {
		applier.installPath = transaction.record(generationInstallName)
		applier.transactionPath = transaction.path
	}
	return applier.installPath
}

func applyGenerationEntry(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
	var applier generationEntryApplier
	return applier.apply(root, transaction, entry)
}

func (applier *generationEntryApplier) apply(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
	destination, err := checkedGenerationDestination(root, entry)
	if err != nil {
		return err
	}
	if entry.Action == createGeneratedFile {
		err := filepublish.LinkNew(root, generationRecordPath(transaction, entry.Stage, entry.stageRecordPath), destination)
		if transaction.scope != composePublicationScope && errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	if entry.Action == removeGeneratedFile {
		// An in-place edit also changes the hard-linked backup. Read that
		// inode before the final check that the destination still names it.
		backup := generationRecordPath(transaction, entry.Backup, entry.backupRecordPath)
		previous, err := root.Lstat(backup)
		if err != nil {
			return err
		}
		if err := checkStaleOutputMarker(root, backup, previous); err != nil {
			return err
		}
	}
	if entry.Path == "luxo.lock" && applier.lockInput != nil {
		if err := checkLockInput(root, transaction, entry, applier.lockInput); err != nil {
			return err
		}
	}
	originalPresent, matches, err := generationApplyIdentityMatches(root, transaction, &entry, destination)
	if err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("generation destination changed after staging")
	}
	switch entry.Action {
	case replaceGeneratedFile:
		if !originalPresent {
			err = filepublish.LinkNew(root, generationRecordPath(transaction, entry.Stage, entry.stageRecordPath), destination)
		} else {
			err = replaceGenerationEntryUsingPath(root, generationRecordPath(transaction, entry.Stage, entry.stageRecordPath), destination, applier.installRecord(transaction), false)
		}
	case removeGeneratedFile:
		err = root.Remove(destination)
	}
	return err
}

func replaceGenerationEntry(root *os.Root, transaction *generationTransaction, anchor, path string, recovering bool) error {
	return replaceGenerationEntryAt(root, transaction, anchor, path, transaction.record(generationInstallName), recovering)
}

func replaceGenerationEntryAt(root *os.Root, transaction *generationTransaction, anchor, path, install string, recovering bool) error {
	return replaceGenerationEntryUsingPath(root, transaction.record(anchor), path, install, recovering)
}

func replaceGenerationEntryUsingPath(root *os.Root, staged, path, install string, recovering bool) error {
	// A successful forward rename consumes the private install name. If linking
	// fails, keep the same cleanup-first retry and error order as recovery.
	if recovering || filepublish.LinkNew(root, staged, install) != nil {
		if err := removeGenerationPath(root, install); err != nil {
			return err
		}
		if err := filepublish.LinkNew(root, staged, install); err != nil {
			return err
		}
	}
	return root.Rename(install, path)
}

func restoreGenerationPublication(root *os.Root) error {
	transaction, err := loadGenerationTransaction(root)
	if err != nil || transaction == nil {
		return err
	}
	data, err := readGenerationRecord(root, transaction, generationJournalName)
	if errors.Is(err, os.ErrNotExist) {
		return cleanGenerationWithoutJournal(root, transaction)
	}
	if err != nil {
		return err
	}
	journal, err := unmarshalGenerationJournal(data)
	if err != nil {
		return fmt.Errorf("read generation journal: %w", err)
	}
	journal.transaction = transaction
	if err := validateGenerationJournal(journal); err != nil {
		return err
	}
	transaction.scope = journal.Scope
	committed, err := generationPhaseReached(root, transaction, generationCommitName)
	if err != nil {
		return err
	}
	rolledBack, err := generationPhaseReached(root, transaction, generationRollbackName)
	if err != nil {
		return err
	}
	prepared, err := generationPhaseReached(root, transaction, generationPreparedName)
	if err != nil {
		return err
	}
	if committed && (!prepared || rolledBack) {
		return fmt.Errorf("inconsistent generation transaction markers")
	}
	if committed {
		return finishCommittedGeneration(root, journal)
	}
	if !prepared {
		if err := discardUnverifiedGenerationLinks(root, journal); err != nil {
			return err
		}
	}
	if !rolledBack {
		if prepared {
			if err := rollbackGenerationPublication(root, journal); err != nil {
				return err
			}
		}
		if err := saveGenerationRecord(root, transaction, generationRollbackName, []byte(generationPhaseMarker)); err != nil {
			return err
		}
	}
	return finishGenerationPublication(root, journal, true)
}

func generationPhaseReached(root *os.Root, transaction *generationTransaction, name string) (bool, error) {
	path := transaction.record(name)
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	marker, err := readGenerationMarker(root, path, info)
	if err != nil {
		return false, fmt.Errorf("invalid generation marker %q: %w", name, err)
	}
	if marker != generationPhaseMarker {
		return false, fmt.Errorf("invalid generation marker %q", name)
	}
	return true, nil
}

func validateGenerationJournal(journal generationJournal) error {
	if journal.Format != generationFormat && journal.Format != legacyGenerationFormat && journal.Format != rawGenerationPathFormat {
		return fmt.Errorf("unsupported generation journal format %d", journal.Format)
	}
	if journal.Scope != "" && journal.Scope != composePublicationScope {
		return fmt.Errorf("unsupported generation journal scope %q", journal.Scope)
	}
	paths := make(map[string]bool, len(journal.Entries))
	destinations := make(map[string]bool, len(journal.Entries))
	requiredDirectories := make(map[string]bool)
	anchors := make(map[string]bool)
	for i, entry := range journal.Entries {
		if !journal.Scope.allows(entry.Path, entry.Action) || paths[entry.Path] ||
			!validGenerationPath(entry.Destination) || destinations[entry.Destination] ||
			(journal.Scope == composePublicationScope || entry.Action != replaceGeneratedFile) && entry.Destination != entry.Path ||
			entry.Path == "luxo.lock" && i != len(journal.Entries)-1 {
			return fmt.Errorf("invalid generation journal entry for %q", entry.Path)
		}
		if !validateGenerationAnchors(entry, anchors) {
			return fmt.Errorf("invalid generation journal anchors for %q", entry.Path)
		}
		paths[entry.Path] = true
		destinations[entry.Destination] = true
		for directory := filepath.Dir(entry.Destination); directory != "."; directory = filepath.Dir(directory) {
			requiredDirectories[directory] = true
		}
	}
	if journal.Scope == composePublicationScope && !validComposePublicationSet(paths) {
		return fmt.Errorf("invalid Compose generation journal file set")
	}
	seenDirectories := make(map[string]bool, len(journal.Directories))
	for _, directory := range journal.Directories {
		if !requiredDirectories[directory.Path] || seenDirectories[directory.Path] ||
			!newGenerationAnchor(anchors, directory.Witness, ".luxo-stage-") {
			return fmt.Errorf("invalid generation journal directory %q", directory.Path)
		}
		seenDirectories[directory.Path] = true
	}
	return nil
}

func (scope generationPublicationScope) allows(path string, action generationFileAction) bool {
	switch scope {
	case "":
		return validGenerationOperation(path, action)
	case composePublicationScope:
		return action == replaceGeneratedFile && validComposePublicationPath(path) ||
			action == createGeneratedFile && path == composeDockerIgnore
	default:
		return false
	}
}

func (scope generationPublicationScope) destination(root *os.Root, operation generationFile) (string, os.FileInfo, error) {
	if scope == composePublicationScope {
		info, err := generationPathInfo(root, operation.path)
		if err == nil && info != nil && info.Mode()&os.ModeSymlink != 0 {
			return "", nil, errors.New("replace the symbolic link with a regular file before publishing Compose outputs")
		}
		return operation.path, info, err
	}
	return inspectGenerationDestination(root, operation.path, operation.action)
}

func (scope generationPublicationScope) creationMode(path string) os.FileMode {
	if scope == composePublicationScope && (path == composeDockerfile || path == composeYAML) {
		return 0755
	}
	return 0644
}

func validateGenerationAnchors(entry generationEntry, anchors map[string]bool) bool {
	switch entry.Action {
	case replaceGeneratedFile:
		return newGenerationAnchor(anchors, entry.Stage, ".luxo-stage-") &&
			(entry.Backup == "" || newGenerationAnchor(anchors, entry.Backup, "old-"))
	case createGeneratedFile:
		return entry.Backup == "" && newGenerationAnchor(anchors, entry.Stage, ".luxo-stage-")
	case removeGeneratedFile:
		return entry.Stage == "" && newGenerationAnchor(anchors, entry.Backup, "old-")
	default:
		return false
	}
}

func newGenerationAnchor(anchors map[string]bool, name, prefix string) bool {
	if !validGenerationAnchor(name, prefix) || anchors[name] {
		return false
	}
	anchors[name] = true
	return true
}

func rollbackGenerationPublication(root *os.Root, journal generationJournal) error {
	var errs []error
	parents := make(map[string]string)
	for _, entry := range slices.Backward(journal.Entries) {
		parent, err := rollbackGenerationEntry(root, journal.transaction, entry)
		if err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", entry.Path, err))
		}
		if parent != "" {
			parents[parent] = entry.Path
		}
	}
	for parent, path := range parents {
		if err := syncGenerationDirectory(root, parent); err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

func rollbackGenerationEntry(root *os.Root, transaction *generationTransaction, entry generationEntry) (string, error) {
	// Once bootstrapped, the ignore file belongs to the project. Leave the
	// public name alone even when the deployment outputs must be rolled back.
	if transaction.scope == composePublicationScope && entry.Action == createGeneratedFile {
		return "", nil
	}
	// Use the recorded physical path. A re-pointed logical link must never
	// redirect rollback into a different target.
	destination := entry.Destination
	if err := checkGenerationParents(root, destination); err != nil {
		if entry.Backup == "" && errors.Is(err, errGenerationParentChanged) {
			return "", nil
		}
		return "", err
	}
	current, err := generationPathInfo(root, destination)
	if err != nil {
		return "", err
	}
	original, err := generationEntryAnchor(root, transaction, entry.Backup, entry.backupRecordPath)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(destination)
	if sameGenerationPath(current, original) {
		// The rollback may be visible because an earlier recovery changed the
		// name and failed to sync it. Confirm durability even on replay.
		if original == nil {
			info, err := generationPathInfo(root, parent)
			if err != nil || info == nil || !info.IsDir() {
				return "", err
			}
		}
		return parent, nil
	}
	if current == nil {
		// Compose only publishes atomic replacements, so missing paths are external.
		if transaction.scope == composePublicationScope {
			return "", nil
		}
		err = filepublish.LinkNew(root, transaction.record(entry.Backup), destination)
	} else {
		staged, stageErr := generationEntryAnchor(root, transaction, entry.Stage, entry.stageRecordPath)
		if stageErr != nil {
			return "", stageErr
		}
		switch {
		case !sameGenerationPath(current, staged) && (entry.Action == createGeneratedFile || transaction.scope == composePublicationScope):
			return "", nil
		case !sameGenerationPath(current, staged):
			return "", fmt.Errorf("generation destination changed outside the transaction")
		case original == nil:
			err = root.Remove(destination)
		default:
			err = replaceGenerationEntry(root, transaction, entry.Backup, destination, true)
		}
	}
	if err != nil {
		return "", err
	}
	return parent, nil
}

func finishGenerationPublication(root *os.Root, journal generationJournal, rollback bool) error {
	if rollback {
		if err := finishGenerationStages(root, journal); err != nil {
			return err
		}
		if err := finishGenerationDirectories(root, journal, true, syncGenerationDirectory); err != nil {
			return err
		}
	} else if err := finishCommittedGenerationNames(root, journal, syncGenerationDirectory); err != nil {
		return err
	}
	return cleanGenerationTransaction(root, journal.transaction)
}

func finishCommittedGenerationNames(root *os.Root, journal generationJournal, confirm func(*os.Root, string) error) error {
	parents := make(map[string]struct{})
	if err := removeGenerationStages(root, journal, parents); err != nil {
		return errors.Join(err, syncGenerationDirectories(root, parents, confirm))
	}
	// The commit is durable. Both sets of removed names can share a sync
	// while the private anchors still make cleanup safe to replay.
	directoryErr := finishGenerationDirectories(root, journal, false, func(_ *os.Root, path string) error {
		parents[path] = struct{}{}
		return nil
	})
	return errors.Join(directoryErr, syncGenerationDirectories(root, parents, confirm))
}

func finishGenerationStages(root *os.Root, journal generationJournal) error {
	parents := make(map[string]struct{})
	return errors.Join(removeGenerationStages(root, journal, parents), syncGenerationDirectories(root, parents, syncGenerationDirectory))
}

func removeGenerationStages(root *os.Root, journal generationJournal, parents map[string]struct{}) error {
	var errs []error
	for _, entry := range journal.Entries {
		if entry.Backup != "" || entry.Stage == "" {
			continue
		}
		parent, err := finishGenerationStage(root, journal.transaction, entry)
		if err != nil {
			errs = append(errs, fmt.Errorf("clean stage for %s: %w", entry.Path, err))
		}
		if parent != "" {
			parents[parent] = struct{}{}
		}
	}
	return errors.Join(errs...)
}

func finishGenerationStage(root *os.Root, transaction *generationTransaction, entry generationEntry) (string, error) {
	if err := checkGenerationParents(root, entry.Destination); err != nil {
		if errors.Is(err, errGenerationParentChanged) {
			return "", nil
		}
		return "", err
	}
	anchor, err := generationPathInfo(root, generationRecordPath(transaction, entry.Stage, entry.stageRecordPath))
	if err != nil || anchor == nil {
		return "", err
	}
	parent := filepath.Dir(entry.Destination)
	directory, err := generationPathInfo(root, parent)
	if err != nil || directory == nil || !directory.IsDir() {
		return "", err
	}
	_, err = removeGenerationStage(root, filepath.Join(parent, entry.Stage), anchor)
	// A previous recovery may have removed this name before syncing the
	// directory. Flush the parent whenever the journal still has its anchor.
	return parent, err
}

func removeGenerationStageWithFileInfo(root *os.Root, path string, owned os.FileInfo) (bool, error) {
	return removeGenerationStageMatching(root, path, func(info os.FileInfo) bool {
		return sameGenerationPath(info, owned)
	})
}

func removeGenerationStageMatching(root *os.Root, path string, matches func(os.FileInfo) bool) (bool, error) {
	current, err := generationPathInfo(root, path)
	if err != nil || current == nil || !current.Mode().IsRegular() || !matches(current) {
		return false, err
	}
	if err := root.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}

func createGenerationDirectory(root *os.Root, transaction *generationTransaction, directory generationDirectory) error {
	if err := checkGenerationParents(root, directory.Path); err != nil {
		return err
	}
	if err := root.Mkdir(directory.Path, 0755); err != nil {
		return err
	}
	created, err := root.Lstat(directory.Path)
	if err != nil {
		return err
	}
	marker := filepath.Join(directory.Path, directory.Witness)
	if err := filepublish.LinkNew(root, transaction.record(directory.Witness), marker); err != nil {
		current, statErr := root.Lstat(directory.Path)
		if statErr == nil && os.SameFile(created, current) {
			statErr = root.Remove(directory.Path)
		}
		return errors.Join(err, statErr)
	}
	return syncGenerationDirectory(root, directory.Path)
}

func finishGenerationDirectories(root *os.Root, journal generationJournal, rollback bool, confirm func(*os.Root, string) error) error {
	for _, directory := range slices.Backward(journal.Directories) {
		if err := finishGenerationDirectory(root, journal.transaction, directory, rollback, confirm); err != nil {
			return fmt.Errorf("clean generation directory %s: %w", directory.Path, err)
		}
	}
	return nil
}

func finishGenerationDirectory(root *os.Root, transaction *generationTransaction, directory generationDirectory, rollback bool, confirm func(*os.Root, string) error) error {
	if rollback {
		if retired, err := finishRetiredGenerationDirectory(root, transaction, directory, confirm); retired || err != nil {
			return err
		}
	}
	if err := checkGenerationParents(root, directory.Path); err != nil {
		if errors.Is(err, errGenerationParentChanged) {
			return nil
		}
		return err
	}
	current, err := generationPathInfo(root, directory.Path)
	if err != nil || current == nil || !current.IsDir() {
		return err
	}
	marker := filepath.Join(directory.Path, directory.Witness)
	attached, err := generationPathInfo(root, marker)
	if err != nil {
		return err
	}
	witness, err := generationAnchor(root, transaction, directory.Witness)
	if attached == nil && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || witness == nil {
		return err
	}
	if attached == nil {
		// A prior attempt can unlink the marker and fail to sync the directory.
		// Confirm the directory without modifying any remaining names.
		return confirm(root, directory.Path)
	}
	if !sameGenerationPath(attached, witness) {
		return nil
	}
	if rollback {
		entries, err := readGenerationDirectory(root, directory.Path, current)
		if err != nil {
			return err
		}
		if len(entries) == 1 && entries[0].Name() == directory.Witness {
			return retireGenerationDirectory(root, transaction, directory, current, attached, confirm)
		}
	}
	if err := root.Remove(marker); err != nil {
		return err
	}
	return confirm(root, directory.Path)
}

func readGenerationDirectory(root *os.Root, path string, expected os.FileInfo) ([]os.DirEntry, error) {
	directory, err := filepublish.OpenDirectory(root, path)
	if err != nil {
		return nil, err
	}
	info, err := directory.Stat()
	if err != nil || !sameGenerationPath(info, expected) {
		return nil, errors.Join(err, fmt.Errorf("generation directory changed while opening"), directory.Close())
	}
	entries, err := directory.ReadDir(2)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return entries, errors.Join(err, directory.Close())
}

func retiredGenerationDirectoryPath(transaction *generationTransaction, directory generationDirectory) string {
	return transaction.record(directory.Witness + "-directory")
}

func retireGenerationDirectory(root *os.Root, transaction *generationTransaction, directory generationDirectory, expected, witness os.FileInfo, confirm func(*os.Root, string) error) error {
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	current, err := generationPathInfo(root, directory.Path)
	if err != nil || !sameGenerationPath(current, expected) {
		return err
	}
	marker, err := generationPathInfo(root, filepath.Join(directory.Path, directory.Witness))
	if err != nil || !sameGenerationPath(marker, witness) {
		return err
	}
	retired := retiredGenerationDirectoryPath(transaction, directory)
	if existing, err := generationPathInfo(root, retired); err != nil {
		return err
	} else if existing != nil {
		return fmt.Errorf("generation directory cleanup slot already exists")
	}
	// Move the directory with its witness in place. Once in the transaction's
	// private directory, its empty cleanup slot can be retried after unlink.
	if err := root.Rename(directory.Path, retired); err != nil {
		return err
	}
	_, err = finishRetiredGenerationDirectory(root, transaction, directory, confirm)
	return err
}

func finishRetiredGenerationDirectory(root *os.Root, transaction *generationTransaction, directory generationDirectory, confirm func(*os.Root, string) error) (bool, error) {
	retired := retiredGenerationDirectoryPath(transaction, directory)
	current, err := generationPathInfo(root, retired)
	if err != nil || current == nil {
		return false, err
	}
	if !current.IsDir() {
		return true, fmt.Errorf("invalid generation directory cleanup slot")
	}
	entries, err := readGenerationDirectory(root, retired, current)
	if err != nil {
		return true, err
	}
	if len(entries) > 1 || len(entries) == 1 && entries[0].Name() != directory.Witness {
		return true, fmt.Errorf("unexpected contents in generation directory cleanup slot")
	}
	if len(entries) == 1 {
		anchor, err := generationAnchor(root, transaction, directory.Witness)
		if err != nil {
			return true, err
		}
		marker := filepath.Join(retired, directory.Witness)
		info, err := generationPathInfo(root, marker)
		if err != nil || !sameGenerationPath(info, anchor) {
			return true, errors.Join(err, fmt.Errorf("invalid retired generation directory witness"))
		}
		if err := confirm(root, filepath.Dir(directory.Path)); err != nil {
			return true, err
		}
		if err := confirm(root, transaction.path); err != nil {
			return true, err
		}
		if err := root.Remove(marker); err != nil {
			return true, err
		}
	}
	return true, root.Remove(retired)
}

func openGenerationRoot() (root *os.Root, err error) {
	// Hold the original cwd while resolving the absolute name. The project
	// guard and journal recovery must use that directory before any planning.
	current, err := os.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := current.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
			if root != nil {
				err = errors.Join(err, root.Close())
				root = nil
			}
		}
	}()
	cwd, err := captureGenerationFileIdentity(current)
	if err != nil {
		return nil, err
	}
	directory, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	root, err = os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	if err := checkGenerationRootIdentity(root, cwd); err != nil {
		return nil, errors.Join(fmt.Errorf("verify generation project root: %w", err), root.Close())
	}
	return root, nil
}

func readGenerationRecord(root *os.Root, transaction *generationTransaction, name string) ([]byte, error) {
	path := transaction.record(name)
	original, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !original.Mode().IsRegular() {
		return nil, fmt.Errorf("generation record %s must be a regular file", name)
	}
	file, err := filepublish.OpenVerifiedExistingReadOnly(root, path, original)
	if err != nil {
		return nil, fmt.Errorf("open generation record %s: %w", name, err)
	}
	data, err := io.ReadAll(file)
	return data, errors.Join(err, file.Close())
}

func saveGenerationRecord(root *os.Root, transaction *generationTransaction, name string, data []byte) error {
	if err := installGenerationRecord(root, transaction, name, data); err != nil {
		return err
	}
	return syncGenerationDirectory(root, transaction.path)
}

func installGenerationRecord(root *os.Root, transaction *generationTransaction, name string, data []byte) error {
	staged, err := filepublish.Stage(root, transaction.path, data, 0600, false)
	if err != nil {
		return err
	}
	if err := root.Rename(staged, transaction.record(name)); err != nil {
		return errors.Join(err, root.Remove(staged))
	}
	return nil
}

func knownGenerationRecord(name string) bool {
	return name == generationJournalName || name == generationCommitName || name == generationPreparedName || name == generationRollbackName ||
		name == generationInstallName ||
		validGenerationAnchor(name, "old-") || validGenerationAnchor(name, ".luxo-stage-")
}

func syncGenerationDirectories(root *os.Root, directories map[string]struct{}, confirm func(*os.Root, string) error) error {
	for path := range directories {
		if err := confirm(root, path); err != nil {
			return fmt.Errorf("sync publication directory %s: %w", path, err)
		}
	}
	return nil
}

func syncGenerationDirectory(root *os.Root, path string) error {
	// Windows does not support syncing a directory via os.File.Sync.
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := filepublish.OpenDirectory(root, path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func generationPathInfo(root *os.Root, path string) (os.FileInfo, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return info, err
}

func generationAnchor(root *os.Root, transaction *generationTransaction, name string) (os.FileInfo, error) {
	if name == "" {
		return nil, nil
	}
	return generationAnchorAt(root, transaction.record(name), name)
}

func generationAnchorAt(root *os.Root, path, name string) (os.FileInfo, error) {
	info, err := root.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("generation recovery anchor %q is not a regular file", name)
	}
	return info, err
}

func sameGenerationPath(left, right os.FileInfo) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return os.SameFile(left, right)
}

func removeGenerationPath(root *os.Root, path string) error {
	err := root.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func validGenerationPath(path string) bool {
	if !filepath.IsLocal(path) || path == "." || path != filepath.Clean(path) {
		return false
	}
	first, _, _ := strings.Cut(path, string(filepath.Separator))
	return !strings.EqualFold(first, generationGuardPath) &&
		!strings.EqualFold(first, generationTransactionPath) && !validGenerationPrivateName(first) &&
		!strings.EqualFold(first, ".git")
}

func validGenerationOperation(path string, action generationFileAction) bool {
	if !validGenerationPath(path) || action > removeGeneratedFile {
		return false
	}
	if path == "luxo.lock" || path == "luxo.schema.json" {
		return action == replaceGeneratedFile
	}
	separator := string(filepath.Separator)
	root, tail, _ := strings.Cut(path, separator)
	module, leaf, _ := strings.Cut(tail, separator)
	switch root {
	case "service":
		kind, name, ok := strings.Cut(leaf, separator)
		if !ok || strings.Contains(name, separator) {
			return false
		}
		if kind == "resolver" {
			return name == "resolver.go" && action == createGeneratedFile
		}
		return kind == "luxo" && strings.HasSuffix(name, ".gen.go") && action != createGeneratedFile
	case "lucis":
		if action == createGeneratedFile {
			return false
		}
		if leaf == "main.gen.go" {
			return true
		}
		name, entry, ok := strings.Cut(leaf, separator)
		return ok && entry == "main.gen.go" && codegen.ModuleEntryDirectory(name) == filepath.ToSlash(filepath.Dir(path))
	case "internal":
		return module == "luxotypes" && leaf == "enum.gen.go" && action != createGeneratedFile
	}
	return false
}

type generationLeafKind uint8

const (
	generationLeafUnobserved generationLeafKind = iota
	generationLeafDirect
	generationLeafLink
)

type resolvedGenerationDestination struct {
	path   string
	info   os.FileInfo
	direct bool
}

// Observe each parent before taking the leaf identity. Canonical paths can
// use prefixes of the input. A link continues in the full component resolver.
func resolveGenerationDestination(root *os.Root, path string, action generationFileAction) (resolvedGenerationDestination, error) {
	return resolveGenerationPath(root, path, action, true)
}

func resolveGenerationPath(root *os.Root, path string, action generationFileAction, needIdentity bool) (resolvedGenerationDestination, error) {
	if action != replaceGeneratedFile {
		return resolvedGenerationDestination{path: path}, nil
	}
	if !validGenerationPath(path) {
		return resolveGenerationComponents(root, ".", strings.Split(path, string(filepath.Separator)), 0)
	}
	leaf := generationLeafUnobserved
	start, err := observeGenerationParentPrefix(root, path, true)
	if err != nil {
		return resolvedGenerationDestination{}, err
	}
	if !needIdentity && start != 0 && start == strings.LastIndexByte(path, filepath.Separator)+1 {
		leaf, err = observeGenerationLeaf(root, path)
		if err != nil {
			return resolvedGenerationDestination{}, err
		}
	}
	for {
		next := strings.IndexByte(path[start:], filepath.Separator)
		end := len(path)
		if next >= 0 {
			end = start + next
		}
		candidate := path[:end]
		var info os.FileInfo
		if leaf == generationLeafUnobserved {
			info, err = generationPathInfo(root, candidate)
			if err != nil {
				return resolvedGenerationDestination{}, err
			}
		}
		if leaf == generationLeafLink || info != nil && info.Mode()&os.ModeSymlink != 0 {
			directory, pending, err := readGenerationLink(root, filepath.Dir(candidate), candidate)
			if err != nil {
				return resolvedGenerationDestination{}, err
			}
			if next >= 0 {
				pending = append(pending, strings.Split(path[end+1:], string(filepath.Separator))...)
			}
			return resolveGenerationComponents(root, directory, pending, 1)
		}
		if next == -1 {
			if validGenerationOperation(path, createGeneratedFile) {
				return resolvedGenerationDestination{}, fmt.Errorf("generation link must target a project file")
			}
			return resolvedGenerationDestination{path: path, info: info, direct: true}, nil
		}
		if info != nil && !info.IsDir() {
			return resolvedGenerationDestination{}, &os.PathError{Op: "resolve", Path: candidate, Err: syscall.ENOTDIR}
		}
		start = end + 1
	}
}

func readGenerationLink(root *os.Root, directory, path string) (string, []string, error) {
	target, err := root.Readlink(path)
	if err != nil {
		return "", nil, err
	}
	directory, target, err = resolveGenerationLink(root, directory, target)
	if err != nil {
		return "", nil, err
	}
	components := strings.FieldsFunc(target, func(c rune) bool { return c <= 255 && os.IsPathSeparator(byte(c)) })
	return directory, components, nil
}

func inspectGenerationDestination(root *os.Root, path string, action generationFileAction) (string, os.FileInfo, error) {
	destination, err := resolveGenerationDestination(root, path, action)
	if err != nil {
		return "", nil, err
	}
	if destination.direct {
		return path, destination.info, nil
	}
	if err := checkGenerationParents(root, destination.path); err != nil {
		return "", nil, err
	}
	info, err := generationPathInfo(root, destination.path)
	return destination.path, info, err
}

func resolveGenerationComponents(root *os.Root, directory string, pending []string, links int) (resolvedGenerationDestination, error) {
	for len(pending) > 0 {
		component := pending[0]
		pending = pending[1:]
		switch component {
		case ".":
			continue
		case "..":
			if directory == "." {
				return resolvedGenerationDestination{}, fmt.Errorf("generation link must target a project file")
			}
			if _, err := root.Lstat(directory); err != nil {
				return resolvedGenerationDestination{}, err
			}
			directory = filepath.Dir(directory)
			continue
		}
		candidate := filepath.Join(directory, component)
		if !validGenerationPath(candidate) {
			return resolvedGenerationDestination{}, fmt.Errorf("generation link must target a project file")
		}
		info, err := generationPathInfo(root, candidate)
		if err != nil {
			return resolvedGenerationDestination{}, err
		}
		if info == nil || info.Mode()&os.ModeSymlink == 0 {
			if info != nil && len(pending) != 0 && !info.IsDir() {
				return resolvedGenerationDestination{}, &os.PathError{Op: "resolve", Path: candidate, Err: syscall.ENOTDIR}
			}
			directory = candidate
			continue
		}
		if links >= 255 {
			return resolvedGenerationDestination{}, fmt.Errorf("too many symbolic links resolving generation destination")
		}
		links++
		next, components, err := readGenerationLink(root, directory, candidate)
		if err != nil {
			return resolvedGenerationDestination{}, err
		}
		directory = next
		pending = append(components, pending...)
	}
	if !validGenerationPath(directory) || validGenerationOperation(directory, createGeneratedFile) {
		return resolvedGenerationDestination{}, fmt.Errorf("generation link must target a project file")
	}
	return resolvedGenerationDestination{path: directory}, nil
}

func resolveGenerationLink(root *os.Root, directory, target string) (string, string, error) {
	if filepath.IsAbs(target) || len(target) != 0 && os.IsPathSeparator(target[0]) {
		if filepath.VolumeName(target) == "" {
			target = filepath.VolumeName(root.Name()) + target
		}
		if target != filepath.Clean(target) {
			return "", "", fmt.Errorf("absolute generation link must use a clean project path")
		}
		relative, err := filepath.Rel(root.Name(), target)
		return ".", relative, err
	}
	if filepath.VolumeName(target) != "" {
		return "", "", fmt.Errorf("unsupported volume-relative symbolic link")
	}
	return directory, target, nil
}

func checkedGenerationDestination(root *os.Root, entry generationEntry) (string, error) {
	actual, err := resolveGenerationPath(root, entry.Path, entry.Action, false)
	if err != nil {
		return "", err
	}
	if actual.path != entry.Destination {
		return "", fmt.Errorf("generation destination changed since preparation")
	}
	return actual.path, checkGenerationParents(root, actual.path)
}

func checkGenerationParents(root *os.Root, path string) error {
	if filepath.Dir(path) == "." {
		return nil
	}
	observed, observationErr := observeDeepGenerationParents(root, path)
	if observed {
		return observationErr
	}
	err := checkGenerationParentsAfterObservation(root, path)
	if observationErr != nil {
		return errors.Join(err, observationErr)
	}
	return err
}

func checkGenerationParentsOriginal(root *os.Root, path string) error {
	directory := filepath.Dir(path)
	if directory == "." {
		return nil
	}
	if err := checkGenerationParentsOriginal(root, directory); err != nil {
		return err
	}
	return checkGenerationParentDirectory(root, directory)
}

func checkGenerationParentDirectory(root *os.Root, directory string) error {
	info, err := generationPathInfo(root, directory)
	if err != nil {
		return err
	}
	if info != nil && !info.IsDir() {
		return fmt.Errorf("%s: %w", directory, errGenerationParentChanged)
	}
	return nil
}

func validGenerationAnchor(name, prefix string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && strings.HasPrefix(name, prefix)
}

// Retain one piece of text in pending sync batches. The path is only needed
// for a generated write or the default publication diagnostic.
type generationErrorContext struct {
	text string
	kind generationErrorKind
}

type generationErrorKind uint8

const (
	generationLiteralError generationErrorKind = iota
	generationPublishError
	generationWriteError
)

func (file generationFile) failureContext() generationErrorContext {
	return newGenerationErrorContext(file.errorContext, file.path, file.writeErrorPath)
}

func (entry generationEntry) failureContext() generationErrorContext {
	return newGenerationErrorContext(entry.errorContext, entry.Path, entry.writeErrorPath)
}

func newGenerationErrorContext(scope, path string, writePath bool) generationErrorContext {
	switch {
	case writePath:
		return generationErrorContext{text: path, kind: generationWriteError}
	case scope == "":
		return generationErrorContext{text: path, kind: generationPublishError}
	default:
		return generationErrorContext{text: scope, kind: generationLiteralError}
	}
}

func (context generationErrorContext) wrap(err error) error {
	switch context.kind {
	case generationWriteError:
		return fmt.Errorf("write %s: %w", context.text, err)
	case generationPublishError:
		return fmt.Errorf("publish %s: %w", context.text, err)
	default:
		return fmt.Errorf("%s: %w", context.text, err)
	}
}

// Only a canonical private root and one name can reuse the exact old Join text.
// Recovery has no derived text, and changed roots or names keep the old path.
func generationRecordPath(transaction *generationTransaction, name, cached string) string {
	root := transaction.path
	if cached != "" && strings.HasPrefix(root, generationPrivatePrefix) &&
		!strings.ContainsAny(root, `/\`) && name != "" && name != "." && name != ".." &&
		filepath.Base(name) == name && filepath.VolumeName(name) == "" {
		end := len(root)
		if len(cached) == end+1+len(name) && cached[:end] == root &&
			cached[end] == byte(filepath.Separator) && cached[end+1:] == name {
			return cached
		}
	}
	return transaction.record(name)
}

func generationEntryAnchor(root *os.Root, transaction *generationTransaction, name, cached string) (os.FileInfo, error) {
	if name == "" {
		return nil, nil
	}
	return generationAnchorAt(root, generationRecordPath(transaction, name, cached), name)
}
