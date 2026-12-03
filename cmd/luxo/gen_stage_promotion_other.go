//go:build !darwin && !(linux && (amd64 || arm64))

package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/light-speak/luxo/internal/filepublish"
)

type generationStageDirectory = *os.Root

func (transaction *generationTransaction) openStageDirectory(root *os.Root) (generationStageDirectory, error) {
	return transaction.openVerifiedRecordsRoot(root)
}

func promoteGenerationStage(records generationStageDirectory, name string, owned generationFileIdentity) (err error) {
	anchor, err := generationAnchorAt(records, generationPendingLinkName, name)
	if err != nil {
		return fmt.Errorf("observe new generation stage while anchoring: %w", err)
	}
	if !sameGenerationFileIdentity(owned, anchor) {
		return fmt.Errorf("new generation stage changed while anchoring")
	}
	defer func() {
		err = errors.Join(err, removeGenerationOwnedRecord(records, generationPendingLinkName, anchor))
	}()
	return filepublish.LinkNew(records, generationPendingLinkName, name)
}
