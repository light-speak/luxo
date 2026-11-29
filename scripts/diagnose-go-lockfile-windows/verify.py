"""Bind the current LockFile.Save tree and verify it on native hosted runners."""
from base64 import b64decode
from collections import Counter
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

BASE = "92d5aa60af9924978a7a917dc8be02c5b7df8679"
BASE_TREE = "658ba5b1e778c8a091cef4042ed86c33e27c0041"
TREE = "0e2618090539352c684adbbb3d6b8a31f7a5163f"
PATCH_SHA = "eeb53a9295294549bd7d2455063e9e103a8b0f0a1d3f41aec98ee9f10c74db57"
BRANCH = "refs/heads/diagnostics/lockfile-save-windows-boundaries-main197"
IMPORT = "github.com/light-speak/luxo/"
PACKAGES = ("internal/filepublish", "pkg/lockfile")
STAT_PROBE_TEST = "TestWindowsCaptureWithRestrictedReparseHandle"
STAT_PROBE_BLOCK = "38.4,39.1"
LOOPBACK_STAT_TEST = "TestWindowsCapturePropagatesLoopbackStatDenial"
OPAQUE_PROBE_TEST = "TestWindowsNativeOpaqueCallbackAccessDescriptor"
OPAQUE_PROBE_BLOCK = "54.2,54.146"
NORMALIZER_ERROR_BLOCK = "185.2,185.66"
READBACK_ERROR_BLOCK = "113.4,114.1"
PREVIOUS_WINDOWS_PROBE = {'run': 46211199582, 'attempt': 1, 'diagnostic': 'c0c1cbcf352421834870d414281451109ae41925', 'tree': 'd80b6ec2cc6d2fa95ef4fdae6bec4b41ab01b539', 'artifact': 15290052210, 'artifactSHA256': 'fa635116bdbc96dd3fa99ef57df593408e2e28a9209b98289400be5363ae1a13', 'tests': 278, 'accessStatements': [98, 104]}
PREVIOUS_WINDOWS_OPAQUE_FAILURES = (
    {"run": 46215682797, "attempt": 1, "diagnostic": "d21cb2603b4b65a0a8b3302fcce31fab26f9f92c",
     "artifact": 15291842774, "artifactSHA256": "a6b20dda7655deab45e848df82ecbb6648bdb8d1bb0bb5145368556ac796d3b6",
     "failure": "ACE count changed", "nativeSDDLBlockHit": 0},
    {"run": 46216754080, "attempt": 1, "diagnostic": "7aaad38f049be4470733eb41890f36ef09df3a08",
     "artifact": 15292670445, "artifactSHA256": "aad06ed65b5ea83b34c763463ef27d4c4ed1b30f4dd726d0052fcc83a040cc04",
     "failure": "restore differed from pre-normalized fingerprint", "nativeSDDLBlockHit": 1},
)

CHANGED_DESTINATION_TESTS = {
    "TestReplaceExistingRejectsChangedDestination",
    "TestReplaceExistingRejectsChangedDestination/removed",
    "TestReplaceExistingRejectsChangedDestination/replaced",
}
COMMON_LOCKFILE_TESTS = {
    "TestLoadNonExistent",
    "TestLoadUnreadable",
    "TestSavePublishesNewAndReplacementLocks",
    "TestSavePreservesDirectoryTarget",
    "TestSavePreservesReadOnlyLock",
}
REQUIRED_TESTS = {
    "linux": {
        PACKAGES[0]: CHANGED_DESTINATION_TESTS | {
            "TestReplacePreservesLinuxNamedACL",
            "TestReplacePreservesLinuxAbsentACLUnderInheritance",
            "TestLinuxReplaceRejectsUnwritableDirectory",
            "TestReplaceRejectsNonRegularUnixPath",
        },
        PACKAGES[1]: COMMON_LOCKFILE_TESTS | {
            "TestSaveShortWritePreservesPreviousLock",
            "TestSavePublishesReplacementWithoutTruncatingOpenLock",
            "TestSaveShortWriteCleansStaging",
        },
    },
    "windows": {
        PACKAGES[0]: CHANGED_DESTINATION_TESTS | {
            "TestReplacePreservesWindowsAccessDescriptor",
            "TestReplacePreservesWindowsAccessDescriptor/inherited",
            "TestReplacePreservesWindowsAccessDescriptor/protected",
            "TestReplacePreservesWindowsAccessDescriptor/managed-inheritance",
            "TestRegularFileWindowsAccessRetainsOwnerAndEnforcement",
            "TestWindowsLinkTargetInheritsVolumeForRootRelativePath",
            "TestWindowsOpenExistingRejectsNonRegularMetadata",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/first",
            "TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/existing",
            "TestWindowsStageRejectsFileHandleWithoutReadControl",
            "TestWindowsStagePreservesSourceWhenParentIsMissing",
            "TestWindowsStageRejectsUnpreservedAccessMetadata",
            "TestWindowsStageRejectsUnpreservedAccessMetadata/restore-denied",
            "TestWindowsStageRejectsUnpreservedAccessMetadata/descriptor-mismatch",
            "TestWindowsReplacePreservesNativeSymlinkTargets",
            "TestWindowsReplacePreservesNativeSymlinkTargets/relative",
            "TestWindowsReplacePreservesNativeSymlinkTargets/absolute",
            "TestWindowsReplacePreservesNativeSymlinkCycleError",
            "TestWindowsReplacePreservesInvalidDestinationError",
            "TestWindowsResolveTargetPreservesRemovedLinkError",
            "TestWindowsResolveTargetKeepsLinkBudgetAfterReplacement",
            STAT_PROBE_TEST,
            STAT_PROBE_TEST + "/restricted",
            OPAQUE_PROBE_TEST,
            OPAQUE_PROBE_TEST + "/standard-control",
            OPAQUE_PROBE_TEST + "/opaque-callback",
        },
        PACKAGES[1]: COMMON_LOCKFILE_TESTS,
    },
}
COMMON_PUBLICATION_BLOCKS = ("116.4,117.1", "124.3,125.1", "127.3,128.1", "150.3,151.1")
REQUIRED_PUBLICATION_BLOCKS = {
    "linux": COMMON_PUBLICATION_BLOCKS + ("181.4,182.1",),
    "windows": COMMON_PUBLICATION_BLOCKS + (
        "208.3,209.1", "38.4,39.1", "66.3,67.1", "120.3,121.1", "190.3,191.17",
        "194.3,194.32", "197.2,197.45", "198.3,199.1", "205.3,206.1", "211.2,212.19",
        "51.2,51.68", "51.70,51.95", "107.3,108.1", "162.3,163.1",
        "185.4,186.1", "192.4,193.1", "200.2,200.98",
    ),
}
REQUIRED_WINDOWS_ACCESS_BLOCKS = (
    "29.3,30.1", "49.3,50.1", "89.3,89.47", "90.4,91.1", "92.3,92.80", "100.3,101.1",
    "64.3,65.1", "109.4,110.1", "128.2,128.149", "121.5,122.1",
    "69.3,70.1", "134.3,135.1", "150.3,151.1", "154.3,155.1", "164.3,165.1", "168.3,169.1",
)
MULTI_STATEMENT_BLOCKS = {("filepublish.go", "190.3,191.17"): 2, ("filepublish.go", "211.2,212.19"): 2}
PREVIOUS_WINDOWS_FOLLOWUP = {
    "artifact": 15288158874,
    "artifactSHA256": "e04d92f09b1dd56236ea453bab807240b5e610c15dd10cf1772ddde062fb422b",
    "attempt": 1,
    "diagnostic": "cf7f2c914a64d419735948aed2e5b788011428fb",
    "run": 46208859861,
    "tree": "6fd414c56a4fd059b15d50ea302079add2bfad43",
}
PREVIOUS_DUAL_NATIVE = {
    "run": 46192923958, "attempt": 1, "diagnostic": "2e9937465d971accc045cdc41bd5a3f4101c8575",
    "tree": "8bd65fe2f1add03ac3d39f1041df7c48266bcfe8",
    "linux": {"artifact": 15282149188, "artifactSHA256": "830f6a90c5917eb01efc41e95ce72d20c5defeb1fa12735294013b0618420633"},
    "windows": {"artifact": 15282047853, "artifactSHA256": "b2ffc5c7514974578acb72371224f87decf3cdccd170db18e44bcbdda02b3975"},
}
PREVIOUS_WINDOWS = {
    "run": 46168105712, "attempt": 1, "artifact": 15272511277,
    "artifactSHA256": "60d21b0751fb265b1b8b59265012f3805a7fc6c5a72bcb2cee36a7908ad9a618",
    "base": "73ad84d4ae117a62e9bbe81203e784727753878f", "tree": "4c409abb9046b13fe162e198ce03f9054425eb23",
}
DARWIN = {"tree": "53189f131b03430e1608a0bb2455c17cba78d1ab",
          "go": "go1.27.4", "os": "darwin", "arch": "arm64", "race": True,
          "statementCoveragePercent": {"pkg/lockfile": 99.9, "internal/filepublish": 93.1}}

DIAGNOSTIC_PARENT = "552b04d2a06e1623c47babae812deb770d6d7e5a"
DIAGNOSTIC_PATHS = (
    "scripts/diagnose-go-lockfile-windows/product.patch.b64",
    "scripts/diagnose-go-lockfile-windows/verify.py",
    "scripts/diagnose-go-lockfile-windows/verify_test.py",
)
PREVIOUS_WINDOWS_PASSED_TESTS = {'internal/filepublish': {'TestInspectOpenedTargetRejectsClosedHandle',
                          'TestLinkNewPreservesPublishedFileOnCollision',
                          'TestOpenExistingRejectsDifferentIdentityAndClosedRoot',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl/original',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl/staged',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute/original',
                          'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute/staged',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/access-denied',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/access-mask',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/inherit-only',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/inheritance-control',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/inherited-entry',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/mandatory-label',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/owner',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/principal',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/propagation-markers',
                          'TestRegularFileWindowsAccessRetainsOwnerAndEnforcement/protection',
                          'TestReplaceAcceptsRelativeDestination',
                          'TestReplaceExistingRejectsChangedDestination',
                          'TestReplaceExistingRejectsChangedDestination/removed',
                          'TestReplaceExistingRejectsChangedDestination/replaced',
                          'TestReplacePreservesWindowsAccessDescriptor',
                          'TestReplacePreservesWindowsAccessDescriptor/inherited',
                          'TestReplacePreservesWindowsAccessDescriptor/managed-inheritance',
                          'TestReplacePreservesWindowsAccessDescriptor/protected',
                          'TestReplaceReportsDestinationPathErrors',
                          'TestStageCleansUpWhenMetadataCannotBeApplied',
                          'TestStagePreservesExplicitMode',
                          'TestStageReportsMissingDirectory',
                          'TestStageUsesRequestedDirectory',
                          'TestStageUsesRequestedDirectory/.',
                          'TestStageUsesRequestedDirectory/nested',
                          'TestStageUsesSelectedCreateOperation',
                          'TestWindowsAccessNormalizerPreservesNullDACL',
                          'TestWindowsAccessReapplyRejectsMissingDACL',
                          'TestWindowsLinkTargetInheritsVolumeForRootRelativePath',
                          'TestWindowsOpenExistingRejectsNonRegularMetadata',
                          'TestWindowsReplacePreservesNativeSymlinkCycleError',
                          'TestWindowsReplacePreservesNativeSymlinkTargets',
                          'TestWindowsReplacePreservesNativeSymlinkTargets/absolute',
                          'TestWindowsReplacePreservesNativeSymlinkTargets/relative',
                          'TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles',
                          'TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/existing',
                          'TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles/first',
                          'TestWindowsStagePreservesSourceWhenParentIsMissing',
                          'TestWindowsStageRejectsFileHandleWithoutReadControl',
                          'TestWindowsStageRejectsInvalidNativeBasename',
                          'TestWindowsStageRejectsInvalidNativeBasename/embedded-nul',
                          'TestWindowsStageRejectsInvalidNativeBasename/unicode-length-limit',
                          'TestWindowsStageRejectsUnpreservedAccessMetadata',
                          'TestWindowsStageRejectsUnpreservedAccessMetadata/descriptor-mismatch',
                          'TestWindowsStageRejectsUnpreservedAccessMetadata/restore-denied'},
 'pkg/lockfile': {'FuzzReadLock',
                  'FuzzReadLock/seed#0',
                  'FuzzReadLock/seed#1',
                  'FuzzReadLock/seed#2',
                  'FuzzReadLock/seed#3',
                  'FuzzReadLock/seed#4',
                  'FuzzReadLock/seed#5',
                  'FuzzReadLock/seed#6',
                  'FuzzReadLock/seed#7',
                  'TestAPIContractMetadataSurvivesJSONRoundTrip',
                  'TestAPIID',
                  'TestAPIParamID',
                  'TestBreakingChangeString',
                  'TestBreakingChangeString/changed',
                  'TestBreakingChangeString/removed',
                  'TestBreakingChangeString/required_addition',
                  'TestBreakingChangesCoverAllWireEntities',
                  'TestBreakingChangesDetectRemovedAPIDefaultAfterReload',
                  'TestBreakingChangesDetectRemovedAPIDefaultAfterReload/nullable',
                  'TestBreakingChangesDetectRemovedAPIDefaultAfterReload/required',
                  'TestBreakingChangesProtectWireContracts',
                  'TestBreakingChangesRejectsAddingRequiredNullableAPIParameter',
                  'TestCRUDPluralCorrectionReservesOldIDs',
                  'TestCRUDPluralNamesMatchGeneratedRoutes',
                  'TestCRUDPluralNamesMatchGeneratedRoutes/Address',
                  'TestCRUDPluralNamesMatchGeneratedRoutes/Box',
                  'TestCRUDPluralNamesMatchGeneratedRoutes/Gateway',
                  'TestCRUDPluralNamesMatchGeneratedRoutes/Quiz',
                  'TestCRUDPluralNamesMatchGeneratedRoutes/TimeEntry',
                  'TestClassifiedIdentifierLimits',
                  'TestClassifiedIdentifierLimits/events',
                  'TestClassifiedIdentifierLimits/models',
                  'TestClassifiedIdentifierLimits/types',
                  'TestCollectFieldNames',
                  'TestDefaultAPIParametersRequireActiveUniqueIDs',
                  'TestEmptyReservedOmitted',
                  'TestEnsureAPIIDExistingWithNewParam',
                  'TestEventFieldID',
                  'TestExhaustedIdentifiersNeverPersistWrappedAssignments',
                  'TestExhaustedIdentifiersNeverPersistWrappedAssignments/api',
                  'TestExhaustedIdentifiersNeverPersistWrappedAssignments/model',
                  'TestExhaustedIdentifiersNeverPersistWrappedAssignments/param',
                  'TestExtensionBeforeModelPreservesWireContract',
                  'TestFederationForeignKey',
                  'TestFieldID',
                  'TestFormatTypeRef',
                  'TestFormatTypeRef/generic',
                  'TestFormatTypeRef/nullable_list',
                  'TestFormatTypeRef/scalar',
                  'TestFormatTypeRef/tuple',
                  'TestFormatTypeRef/void',
                  'TestHasCrudDirective',
                  'TestIdentifierSpacesAreIndependent',
                  'TestInferredAPIParametersReceiveStableIDs',
                  'TestInferredAPIParametersReceiveStableIDs/existsUserByIdIn',
                  'TestInferredAPIParametersReceiveStableIDs/getUserByName',
                  'TestInferredAPIParametersReceiveStableIDs/listTop5UsersByName',
                  'TestInferredAPIParametersReceiveStableIDs/listUsersByAgeBetween',
                  'TestInheritedFieldsKeepChildStableIDs',
                  'TestInternalAPIHelperBoundaries',
                  'TestLoadInvalidJSON',
                  'TestLoadNonExistent',
                  'TestLoadRejectsAmbiguousJSONMetadata',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"contract":null}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"contract":true,"contract":false}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"contrcat":true}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"id":2}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"param_types":{"id":null}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"params":{"id":1,"id":2}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"return_type":"\\ud800"}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"return_type":"�"}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1,"return_type":null}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"apis":{"a":{"id":1},"a":{"id":2}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"models":{"M":{"next_id":1,"fieldz":{}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"models":{"M":{"next_id":2,"fields":{"id":1},"field_types":{"id":"Int","id":"String"}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"models":{"M":{"next_id":3,"fields":{"id":1,"id":2}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"models":{"\\ud800":{"next_id":1,"fields":{}}}}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"reserved_api_ids":[null]}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"reserved_api_ids":null}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"types":null}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"version":1,"ver\\u0073ion":2}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"version":1,"version":2}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"version":null}',
                  'TestLoadRejectsAmbiguousJSONMetadata/{"versoin":2}',
                  'TestLoadRejectsCorruptIdentifierAssignments',
                  'TestLoadRejectsCorruptIdentifierAssignments/null',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":null}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"":{"id":1}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":null}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":-1}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":0}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1,"params":{"":1}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1,"params":{"x":0}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1,"params":{"x":1,"y":1}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1,"params":{"x":1},"reserved":[1]}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1,"params":{"x":2147483646}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1},"b":{"id":1}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"apis":{"a":{"id":1}},"reserved_api_ids":[1]}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"events":{"E":null}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"events":{"E":{"next_id":2,"fields":{"x":-1}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":null}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":{"":{"next_id":1}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":{"M":null}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":{"M":{"next_id":1,"fields":{"x":1}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":{"M":{"next_id":3,"fields":{"x":1,"y":1}}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"models":{"M":{"next_id":3,"reserved":[3]}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"reserved_api_ids":[0]}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"reserved_api_ids":[2,2]}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"types":{"T":null}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"types":{"T":{"next_id":0}}}',
                  'TestLoadRejectsCorruptIdentifierAssignments/{"version":0}',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/duplicate-ID',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/duplicate-member',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/escaped-duplicate-member',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/fraction',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/inactive-ID',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/negative',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/non-integer',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/not-array',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/too-many',
                  'TestLoadSealedDefaultsRejectsMalformedMetadata/zero',
                  'TestLoadSealedMetadataPreservesLegacyAndCanonicalOrder',
                  'TestLoadUnreadable',
                  'TestLoadVersionCompatibility',
                  'TestLockFileMaintenanceCoversExistingReservedIDs',
                  'TestMissingWindowsLockParentStopsAtFilesystemBoundary',
                  'TestMissingWindowsLockParentStopsAtFilesystemBoundary/access_denied_at_ancestor',
                  'TestMissingWindowsLockParentStopsAtFilesystemBoundary/unavailable_volume',
                  'TestModelLockUnmarshalRejectsInvalidInputAtomically',
                  'TestMultipleFilesMultipleModels',
                  'TestNamedLoadDiscoveryRejectsInvalidCallsAndDeduplicates',
                  'TestNew',
                  'TestReadLockOwnsNamesAndValues',
                  'TestReadLockPreservesDecodedNames',
                  'TestReadLockPreservesOmittedDefaults',
                  'TestReadLockRejectsEveryDuplicateMember',
                  'TestReadLockRejectsTruncationAndIncorrectTypes',
                  'TestReadLockRoundTrip',
                  'TestRemovedModelDoesNotRepairReservedCollision',
                  'TestRoundTrip',
                  'TestSaveAndLoad',
                  'TestSaveDoesNotOverwriteWithCorruptAssignments',
                  'TestSaveError',
                  'TestSavePreservesDirectoryTarget',
                  'TestSavePreservesReadOnlyLock',
                  'TestSavePreservesSymbolicLinks',
                  'TestSavePreservesSymbolicLinks/absolute',
                  'TestSavePreservesSymbolicLinks/dangling',
                  'TestSavePreservesSymbolicLinks/existing',
                  'TestSavePublishesNewAndReplacementLocks',
                  'TestSealedKindAndNewCasesAreBreaking',
                  'TestSealedLockKindsRejectInvalidOwnership',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{"Outcome":{"kind":"sealed","next_id":1,"fields":{}}},"apis":{}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Outcome":{"kind":"sealed","kind":"sealed","next_id":1,"fields":{}}}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Outcome":{"kind":"sealed","next_id":2,"fields":{"Value":1}}}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Outcome":{"kind":"unknown","next_id":1,"fields":{}}}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Outcome.Value":{"kind":"sealed","next_id":1,"fields":{}}}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Outcome.Value":{"kind":"sealedVariant","next_id":2,"fields":{"value":1}}}}',
                  'TestSealedLockKindsRejectInvalidOwnership/{"version":2,"models":{},"apis":{},"types":{"Value":{"kind":"sealedVariant","next_id":1,"fields":{}}}}',
                  'TestSealedLockStandardJSONRoundTrip',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges/default-removed',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges/kind-added',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges/kind-removed',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges/required-added',
                  'TestSealedMetadataCompatibilityReportsPreciseChanges/variant-added',
                  'TestSealedPayloadDefaultsPreserveInputCompatibility',
                  'TestSealedTagsAndPayloadIDsSurviveEvolution',
                  'TestSealedUpdateOwnsDeclarationMetadata',
                  'TestSortReserved',
                  'TestUpdateAPIs',
                  'TestUpdateAPIsHonorsCrudOperationsAndExplicitOverrides',
                  'TestUpdateAPIsIncludesInternalClusterEndpoints',
                  'TestUpdateAPIsIncludesNamedLoadEndpoint',
                  'TestUpdateAPIsInjectsPaginateParamIDs',
                  'TestUpdateAPIsNeverReusesReservedParamIDs',
                  'TestUpdateAPIsPreservesExisting',
                  'TestUpdateAPIsWithCrud',
                  'TestUpdateAPIsWithCrudUsesOnlyHandlerParams',
                  'TestUpdateAPIsWithParams',
                  'TestUpdateComputedFieldsReceiveStableIDs',
                  'TestUpdateContractMetadataToleratesMissingRegisteredAPI',
                  'TestUpdateDerivesCountersFromAssignments',
                  'TestUpdateEventsNewEvent',
                  'TestUpdateEventsNilEventsMap',
                  'TestUpdateEventsPreservesExisting',
                  'TestUpdateEventsRemovedEntirely',
                  'TestUpdateEventsRemovedParam',
                  'TestUpdateExhaustionDoesNotMutateOriginal',
                  'TestUpdateExhaustionDoesNotMutateOriginal/api',
                  'TestUpdateExhaustionDoesNotMutateOriginal/event',
                  'TestUpdateExhaustionDoesNotMutateOriginal/model',
                  'TestUpdateExhaustionDoesNotMutateOriginal/param',
                  'TestUpdateExhaustionDoesNotMutateOriginal/type',
                  'TestUpdateExistingModelKeepsIDs',
                  'TestUpdateExtendsAssignsFieldIDs',
                  'TestUpdateExtendsComputedReceivesStableID',
                  'TestUpdateExtendsIdempotent',
                  'TestUpdateExtendsMultipleModules',
                  'TestUpdateExtendsParentNotDeclared',
                  'TestUpdateFieldMetadataReusesCollectedFieldTypes',
                  'TestUpdateModelRemovedEntirely',
                  'TestUpdateNewModel',
                  'TestUpdateOwnsEveryMutableMapAndSlice',
                  'TestUpdateRejectsInvalidOriginal',
                  'TestUpdateRejectsReservedFieldCollision',
                  'TestUpdateRemovedFieldReserved',
                  'TestUpdateRepeatedRemovalPreservesTombstones',
                  'TestUpdateReservesRemovedAPIIDs',
                  'TestUpdateTypesMultipleTypes',
                  'TestUpdateTypesNewType',
                  'TestUpdateTypesNilTypesMap',
                  'TestUpdateTypesPreservesExistingIDs',
                  'TestValidateNilAndFutureLock',
                  'TestValidateRejectsNullInMemoryCatalogs'}}
PREVIOUS_WINDOWS_ACCESS_PROFILE = {'100.3,101.1': [1, True],
 '102.2,102.32': [1, True],
 '103.3,104.1': [1, True],
 '105.2,105.56': [1, True],
 '108.3,108.50': [1, True],
 '109.4,110.1': [1, True],
 '111.3,112.17': [2, True],
 '113.4,114.1': [1, False],
 '115.3,115.33': [1, True],
 '116.4,117.1': [1, True],
 '118.3,118.21': [1, True],
 '119.4,120.18': [2, True],
 '121.5,122.1': [1, True],
 '123.4,123.12': [1, True],
 '124.5,125.1': [1, True],
 '128.2,128.149': [1, True],
 '132.2,133.16': [2, True],
 '134.3,135.1': [1, True],
 '136.2,137.51': [2, True],
 '138.3,139.1': [1, True],
 '140.3,141.1': [1, True],
 '142.2,144.111': [3, True],
 '148.2,149.16': [2, True],
 '150.3,151.1': [1, True],
 '152.2,153.16': [2, True],
 '154.3,155.1': [1, True],
 '156.2,156.40': [1, True],
 '162.2,163.16': [2, True],
 '164.3,165.1': [1, True],
 '166.2,167.16': [2, True],
 '168.3,169.1': [1, True],
 '170.2,170.17': [1, True],
 '171.3,172.28': [2, True],
 '173.4,174.60': [2, True],
 '175.5,176.1': [1, False],
 '177.4,177.54': [1, True],
 '178.5,179.1': [1, True],
 '182.2,182.43': [1, True],
 '183.3,184.1': [1, True],
 '185.2,185.66': [1, False],
 '23.2,24.1': [1, True],
 '27.2,28.16': [2, True],
 '29.3,30.1': [1, True],
 '31.2,32.16': [2, True],
 '33.3,34.1': [1, False],
 '35.2,35.105': [1, True],
 '36.3,37.17': [2, True],
 '38.4,39.1': [1, False],
 '40.3,40.43': [1, True],
 '42.2,42.71': [1, True],
 '46.2,48.16': [3, True],
 '49.3,50.1': [1, True],
 '51.2,51.45': [1, True],
 '52.3,53.1': [1, True],
 '54.2,54.146': [1, False],
 '58.2,59.15': [2, True],
 '60.3,61.1': [1, True],
 '62.2,63.16': [2, True],
 '64.3,65.1': [1, True],
 '66.2,68.16': [3, True],
 '69.3,70.1': [1, True],
 '71.2,77.1': [6, True],
 '78.2,82.56': [6, True],
 '83.3,84.1': [1, True],
 '85.2,88.16': [3, True],
 '89.3,89.47': [1, True],
 '90.4,91.1': [1, True],
 '92.3,92.80': [1, True],
 '94.2,94.47': [1, True],
 '98.2,99.16': [2, True]}
NEW_WINDOWS_BOUNDARY_TESTS = {'TestInspectOpenedTargetRejectsClosedHandle',
 'TestRegularFileWindowsAccessRejectsSnapshotForms',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl/original',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absent-dacl/staged',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute/original',
 'TestRegularFileWindowsAccessRejectsSnapshotForms/absolute/staged',
 'TestStagePreservesExplicitMode',
 'TestStageUsesSelectedCreateOperation',
 'TestWindowsAccessNormalizerPreservesNullDACL',
 'TestWindowsAccessReapplyRejectsMissingDACL',
 'TestWindowsStageRejectsInvalidNativeBasename',
 'TestWindowsStageRejectsInvalidNativeBasename/embedded-nul',
 'TestWindowsStageRejectsInvalidNativeBasename/unicode-length-limit'}
for package, tests in PREVIOUS_WINDOWS_PASSED_TESTS.items():
    REQUIRED_TESTS["windows"][package] |= tests
REQUIRED_TESTS["windows"][PACKAGES[0]] |= NEW_WINDOWS_BOUNDARY_TESTS | {"TestWindowsVerifyPropagatesAbsoluteComparisonError"}
REQUIRED_TESTS["windows"][PACKAGES[0]].add(LOOPBACK_STAT_TEST)


def require(condition, problem):
    if not condition:
        raise RuntimeError(problem)


def git(source, *args):
    return subprocess.check_output(
        ["git", "--no-replace-objects", "-C", source, *args]
    ).decode().strip()


def report_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def bind_diagnostic(source):
    require(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_REF") == BRANCH
            and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("RUNNER_KIND") == "github-hosted", "unexpected hosted workflow")
    diagnostic = git(source, "rev-parse", "HEAD")
    require(diagnostic == os.environ.get("GITHUB_SHA"), "wrong diagnostic checkout")
    require(git(source, "show", "-s", "--format=%P", diagnostic) == DIAGNOSTIC_PARENT,
            "wrong diagnostic parent")
    require(git(source, "diff", "--name-status", DIAGNOSTIC_PARENT, diagnostic).splitlines()
            == ["M\t" + path for path in DIAGNOSTIC_PATHS], "wrong diagnostic changed paths")
    return diagnostic


def bind(source, scratch):
    require(git(source, "rev-parse", "HEAD", "HEAD^{tree}").splitlines() == [BASE, BASE_TREE], "wrong base SHA or tree")
    require(not git(source, "status", "--porcelain"), "source must start clean")
    data = b64decode(Path(__file__).with_name("product.patch.b64").read_text().strip(), validate=True)
    require(sha256(data).hexdigest() == PATCH_SHA, "patch digest differs")
    patch = scratch / "product.patch"
    patch.write_bytes(data)
    git(source, "config", "--local", "core.autocrlf", "false")
    git(source, "apply", "--cached", "--binary", patch)
    require(git(source, "write-tree") == TREE, "staged source differs")
    paths = git(source, "diff", "--cached", "--name-only").splitlines()
    git(source, "checkout-index", "--all", "--force")
    require(not git(source, "diff", "--name-only"), "working source differs")
    return {"base": BASE, "baseTree": BASE_TREE,
            "tree": TREE, "patchSHA256": PATCH_SHA, "changedPaths": paths,
            "previousWindows": PREVIOUS_WINDOWS, "previousDualNative": PREVIOUS_DUAL_NATIVE,
            "previousWindowsFollowup": PREVIOUS_WINDOWS_FOLLOWUP,
            "previousWindowsProbe": PREVIOUS_WINDOWS_PROBE,
            "previousWindowsOpaqueFailures": PREVIOUS_WINDOWS_OPAQUE_FAILURES,
            "localDarwinVerification": DARWIN}


def verify_results(raw, target):
    events = [json.loads(row) for row in raw.splitlines() if row.strip()]
    require(not any(event["Action"] == "fail" for event in events), "native results contain a failed test or package")
    require(not any(event["Action"] == "skip" for event in events), "native results contain a skipped test or package")
    summaries = {}
    for package, required in REQUIRED_TESTS[target].items():
        selected = [event for event in events if event.get("Package") == IMPORT + package]
        passed = {event["Test"] for event in selected if event["Action"] == "pass" and "Test" in event}
        running = {event["Test"] for event in selected if event["Action"] == "run" and "Test" in event}
        skipped = {event["Test"] for event in selected if event["Action"] == "skip" and "Test" in event}
        require(required <= passed and required <= running,
                f"{package} missing required tests: {sorted((required - passed) | (required - running))}")
        require(not required & skipped, f"{package} skipped required tests: {sorted(required & skipped)}")
        counts = Counter((event["Action"], event["Test"]) for event in selected if "Test" in event)
        require(all(counts[(action, test)] == 1 for test in passed | running for action in ("run", "pass")),
                f"{package} missing unique test run/pass")
        require(sum(event["Action"] == "pass" and "Test" not in event for event in selected) == 1,
                f"{package} missing unique package pass")
        summaries[package] = {"passed": len(passed), "required": sorted(required), "skipped": sorted(skipped)}
    return summaries


def verify_coverage(coverage, mode, target):
    lines = coverage.read_text(encoding="utf-8").splitlines()
    require(lines and lines[0] == "mode: " + mode, "coverage mode differs")
    for package in PACKAGES:
        prefix = IMPORT + package + "/"
        require(any(row.startswith(prefix) for row in lines[1:]), f"missing profile for {package}")
    required = REQUIRED_PUBLICATION_BLOCKS[target]
    verify_blocks(lines[1:], "filepublish.go", required)
    if target == "windows":
        verify_blocks(lines[1:], "access_windows.go", REQUIRED_WINDOWS_ACCESS_BLOCKS)
        verify_windows_preservation(lines[1:])
    return required


def verify_windows_preservation(lines):
    prefix = IMPORT + PACKAGES[0] + "/access_windows.go:"
    rows = [row.split() for row in lines if row.startswith(prefix)]
    require(all(len(row) == 3 for row in rows), "invalid Windows access coverage row")
    actual = {row[0][len(prefix):]: (int(row[1]), int(row[2])) for row in rows}
    require(len(rows) == len(actual) and set(actual) == set(PREVIOUS_WINDOWS_ACCESS_PROFILE) and
            all(actual[block][0] == value[0] for block, value in PREVIOUS_WINDOWS_ACCESS_PROFILE.items()),
            "Windows access physical profile differs")
    for block, (_, was_covered) in PREVIOUS_WINDOWS_ACCESS_PROFILE.items():
        require(not was_covered or actual[block][1] > 0, "lost previous Windows access hit: " + block)


def physical_coverage(coverage):
    files = {}
    for row in coverage.read_text(encoding="utf-8").splitlines()[1:]:
        position, statements, count = row.split()
        name = position.rsplit(":", 1)[0]
        current = files.setdefault(name, {"covered": 0, "total": 0, "cold": []})
        current["total"] += int(statements)
        if int(count) > 0:
            current["covered"] += int(statements)
        else:
            current["cold"].append(position.rsplit(":", 1)[1])
    return files


def verify_restricted_stat_probe(raw, windows_profile):
    marker = "restricted-reparse-stat="
    events = (json.loads(row) for row in raw.splitlines() if row.strip())
    outcomes = [event["Output"].partition(marker)[2].partition(" ")[0].strip() for event in events
                if event.get("Package") == IMPORT + PACKAGES[0] and
                event.get("Test") == STAT_PROBE_TEST + "/restricted" and event["Action"] == "output" and
                marker in event.get("Output", "")]
    require(len(outcomes) == 1 and outcomes[0] in
            {"access-denied", "stat-succeeded", "inheritance-unavailable", "security-query-failed"},
            "missing or invalid restricted reparse Stat observation")
    hit = STAT_PROBE_BLOCK not in windows_profile["cold"]
    require(outcomes[0] != "access-denied" or hit, "observed Stat denial did not hit the native block")
    return {"outcome": outcomes[0], "nativeStatErrorBlockHit": hit}


def verify_loopback_stat_probe(raw, windows_profile):
    marker = "loopback-stat="
    observations = []
    for row in raw.splitlines():
        event = json.loads(row)
        if (event["Action"] == "output" and event.get("Package") == IMPORT + PACKAGES[0]
                and event.get("Test") == LOOPBACK_STAT_TEST and marker in event.get("Output", "")):
            observations.append(event["Output"].partition(marker)[2].strip())
    expected = r"access-denied \(control=0x[0-9a-f]+, op=GetFileInformationByHandle, source-preserved=1\)"
    require(len(observations) == 1 and re.fullmatch(expected, observations[0]),
            "missing native loopback Stat error and source preservation witness")
    require(windows_profile["total"] == 104 and STAT_PROBE_BLOCK not in windows_profile["cold"],
            "loopback Stat denial did not cover the production block")
    return {"statDenied": True, "sourcePreserved": True, "nativeStatErrorBlockHit": True}


def verify_opaque_callback_probe(raw, windows_profile):
    marker = "opaque-callback-sddl="
    events = [json.loads(row) for row in raw.splitlines() if row.strip()]
    def observation(suffix):
        outcomes = [event["Output"].partition(marker)[2].split()
                    for event in events if event.get("Package") == IMPORT + PACKAGES[0] and
                    event.get("Test") == OPAQUE_PROBE_TEST + suffix and event["Action"] == "output" and
                    marker in event.get("Output", "")]
        require(len(outcomes) == 1, "missing or duplicate native callback observation")
        fields = outcomes[0]
        retained = int(bool(fields) and fields[0] not in {"native-rejected", "not-retained"})
        require(len(fields) == 6 and fields[1:4] == ["protected-explicit=1", f"retained={retained}", "restored=1"],
                "invalid protected native callback evidence")
        baseline = re.fullmatch(r"baseline-control=(0x[0-9a-f]{4})->(0x[0-9a-f]{4})", fields[4])
        require(baseline is not None, "invalid native DACL baseline controls")
        original, normalized = (int(value, 16) for value in baseline.groups())
        # DACL_PRESENT, DACL_PROTECTED and SELF_RELATIVE stay set. SetSecurityInfo
        # may add the automatic inheritance flag once on the owned baseline.
        require(original & 0x9004 == 0x9004 and normalized in (original, original | 0x0400),
                "unexpected native DACL normalization")
        require(fields[5] == f"restored-control={normalized:#x}", "native restore did not match the normalized control")
        return fields[0], {"original": f"{original:#x}", "normalized": f"{normalized:#x}"}
    ordinary, ordinary_controls = observation("/standard-control")
    require(ordinary == "represented-stage-succeeded", "ordinary native ACE control failed")
    outcome, callback_controls = observation("/opaque-callback")
    require(outcome in {"native-rejected", "not-retained", "sddl-unrepresentable", "represented-stage-rejected",
                        "represented-stage-succeeded"}, "unknown native callback outcome")
    hit = OPAQUE_PROBE_BLOCK not in windows_profile["cold"]
    require(outcome != "sddl-unrepresentable" or hit, "native SDDL rejection did not hit production propagation")
    require(outcome not in {"native-rejected", "not-retained", "represented-stage-succeeded"} or not hit,
            "callback did not reach a rejection but error block changed")
    return {"outcome": outcome, "nativeSDDLRepresentationErrorBlockHit": hit,
            "newErrorEvidence": hit, "notAnExemption": True,
            "protectedExplicitFixture": True, "restoredOriginalDescriptor": True,
            "baselineControls": {"standard-control": ordinary_controls, "opaque-callback": callback_controls},
            "requiresReview": outcome == "represented-stage-rejected" and hit}


def verify_reproduced_callback_probe(raw, profile):
    result = verify_opaque_callback_probe(raw, profile)
    require(result["outcome"] == "sddl-unrepresentable" and result["newErrorEvidence"],
            "previously observed native callback error was not reproduced")
    return result


def verify_native_normalizer(raw, profile):
    marker = "windows-normalizer="
    expected = {
        OPAQUE_PROBE_TEST + "/standard-control": ["represented input-preserved=1"],
        OPAQUE_PROBE_TEST + "/opaque-callback": ["sddl-unrepresentable input-preserved=1"],
    }
    observations = {test: [] for test in expected}
    for row in raw.splitlines():
        event = json.loads(row)
        name = event.get("Test")
        output = event.get("Output", "")
        if (event["Action"] == "output" and event.get("Package") == IMPORT + PACKAGES[0]
                and name in observations and marker in output):
            observations[name].append(output.partition(marker)[2].strip())
    require(observations == expected, "native normalizer input and preservation evidence differs")
    require(NORMALIZER_ERROR_BLOCK not in profile["cold"], "native normalizer error block not covered")
    return {"scope": "direct production normalizer with owned Windows snapshots", "inputPreserved": True,
            "representedControlPassed": True, "sddlErrorBlockHit": True}


def verify_native_second_read(raw, profile):
    marker = "windows-verification-readback="
    events = (json.loads(row) for row in raw.splitlines())
    observations = [event["Output"].partition(marker)[2].strip() for event in events
                    if event["Action"] == "output" and event.get("Package") == IMPORT + PACKAGES[0]
                    and event.get("Test") == OPAQUE_PROBE_TEST + "/opaque-callback"
                    and marker in event.get("Output", "")]
    require(observations == ["sddl-unrepresentable first-represented=1"],
            "native second read evidence differs")
    require(READBACK_ERROR_BLOCK not in profile["cold"], "native second read block not covered")
    return {"scope": "direct verification of a real Windows file with constructed recovery input",
            "firstReadRepresentable": True, "secondReadErrorBlockHit": True}


def verify_blocks(lines, filename, required):
    prefix = IMPORT + PACKAGES[0] + "/" + filename + ":"
    for block in required:
        rows = [row.split() for row in lines if row.startswith(prefix + block + " ")]
        statements = MULTI_STATEMENT_BLOCKS.get((filename, block), 1)
        require(len(rows) == 1 and len(rows[0]) == 3 and rows[0][1] == str(statements) and int(rows[0][2]) > 0,
                f"required publication block not covered: {filename}:{block}")


def verify_native(source, report, scratch, receipt, target):
    require(target == "windows", "this diagnostic only accepts native Windows")
    linux = target == "linux"
    require(sys.platform == ("linux" if linux else "win32"), "wrong native platform")
    require(not linux or os.geteuid() != 0, "Linux permission tests need a non-root runner")
    diagnostic = bind_diagnostic(Path.cwd())
    env = dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOENV="off",
               CGO_ENABLED="1" if linux else "0", TMPDIR=str(scratch), TMP=str(scratch),
               TEMP=str(scratch), GOTMPDIR=str(scratch), LUXO_TEST_WINDOWS_SMB_STAT="1")
    go = json.loads(subprocess.check_output(
        ["go", "env", "-json", "GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "CGO_ENABLED"],
        cwd=source, env=env
    ))
    require(go == {"GOVERSION": "go1.27.1", "GOHOSTOS": target, "GOHOSTARCH": "amd64",
                   "GOOS": target, "GOARCH": "amd64", "CGO_ENABLED": "1" if linux else "0"},
            "unexpected Go environment")
    coverage = report / "coverage.out"
    mode = "atomic" if linux else "set"
    arguments = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=4m"]
    if linux:
        arguments.append("-race")
    arguments += ["-covermode=" + mode, "-coverprofile=" + str(coverage), *["./" + package for package in PACKAGES]]
    receipt.update(go=go, kernel=platform.release(), osVersion=platform.version(), workflowRun=os.environ["GITHUB_RUN_ID"],
                   workflowAttempt=os.environ["GITHUB_RUN_ATTEMPT"], diagnostic=diagnostic,
                   runner=os.environ["RUNNER_KIND"], race=linux, arguments=arguments)
    report_json(report / "binding.json", receipt)
    formatted = subprocess.check_output(["gofmt", "-l", "internal/filepublish/access_windows_test.go"],
                                        cwd=source, env=env, timeout=30)
    (report / "format.txt").write_bytes(formatted)
    require(not formatted.strip(), "Windows test formatting differs")
    results = report / "tests.jsonl"
    with results.open("wb") as log, (report / "stderr.log").open("wb") as errors:
        executed = subprocess.run(arguments, cwd=source, env=env, stdout=log, stderr=errors, timeout=300)
    raw = results.read_text(encoding="utf-8")
    require(executed.returncode == 0, raw[-15_000:])
    summaries = verify_results(raw, target)
    required_blocks = verify_coverage(coverage, mode, target)
    with (report / "vet.txt").open("wb") as output:
        subprocess.run(["go", "vet", "-mod=readonly", "-p=1", *["./" + package for package in PACKAGES]],
                       cwd=source, env=env, stdout=output, stderr=subprocess.STDOUT, check=True, timeout=120)
    require(git(source, "write-tree") == TREE and not git(source, "diff", "--name-only"),
            "native tests changed bound source")
    require(not git(source, "ls-files", "--others", "--exclude-standard"), "native tests left untracked source")
    with (report / "functions.txt").open("wb") as output:
        subprocess.run(["go", "tool", "cover", "-func=" + str(coverage)], cwd=source,
                       env=env, stdout=output, check=True, timeout=30)
    passed = {"packages": summaries, "coverageMode": mode, "requiredFilepublishBlocks": required_blocks}
    if target == "windows":
        passed["requiredWindowsAccessBlocks"] = REQUIRED_WINDOWS_ACCESS_BLOCKS
        passed["physicalCoverage"] = physical_coverage(coverage)
        passed["windowsRestrictedReparseProbe"] = verify_restricted_stat_probe(
            raw, passed["physicalCoverage"][IMPORT + PACKAGES[0] + "/access_windows.go"])
        passed["windowsLoopbackStatProbe"] = verify_loopback_stat_probe(
            raw, passed["physicalCoverage"][IMPORT + PACKAGES[0] + "/access_windows.go"])
        passed["windowsOpaqueCallbackProbe"] = verify_reproduced_callback_probe(
            raw, passed["physicalCoverage"][IMPORT + PACKAGES[0] + "/access_windows.go"])
        passed["windowsNormalizerProbe"] = verify_native_normalizer(
            raw, passed["physicalCoverage"][IMPORT + PACKAGES[0] + "/access_windows.go"])
        passed["windowsReadbackProbe"] = verify_native_second_read(
            raw, passed["physicalCoverage"][IMPORT + PACKAGES[0] + "/access_windows.go"])
        passed["previousWindowsAccessPhysicalStatements"] = sum(value[0] for value in PREVIOUS_WINDOWS_ACCESS_PROFILE.values())
        passed["previousWindowsAccessCoveredStatements"] = sum(value[0] for value in PREVIOUS_WINDOWS_ACCESS_PROFILE.values() if value[1])
        passed["inputScope"] = "owned files and handles, API-created descriptors, and resolver filesystem transitions"
    report_json(report / "passed.json", passed)
    print(f"{target} amd64 verified both packages at {TREE}.")


def main():
    args = sys.argv[1:]
    require(args in (["binding"], ["native", "windows"]), "select binding or native windows")
    scratch_root = Path(".tmp").resolve()
    source = scratch_root / "lockfile-source"
    report = scratch_root / "lockfile-report"
    require(source.is_dir() and not source.is_symlink(), "wrong source path")
    report.mkdir()
    scratch = None
    try:
        with TemporaryDirectory(prefix="lockfile-test.", dir=scratch_root) as directory:
            scratch = Path(directory)
            receipt = bind(source, scratch)
            if args[0] == "native":
                verify_native(source, report, scratch, receipt, args[1])
            else:
                report_json(report / "binding.json", receipt)
                print(TREE)
    finally:
        if scratch is not None:
            require(not scratch.exists(), "native scratch was not removed")
            report_json(report / "cleanup.json", {"scratchRemoved": True})


if __name__ == "__main__":
    main()
