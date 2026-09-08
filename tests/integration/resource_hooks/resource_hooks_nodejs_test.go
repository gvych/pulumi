// Copyright 2025, Pulumi Corporation.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ints

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/pkg/v3/testing/integration"
	"github.com/pulumi/pulumi/tests/testutil"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest // ProgramTest calls t.Parallel()
func TestNodejsResourceHooks(t *testing.T) {
	// ProgramTest runs `pulumi refresh` between the step-1 validation and the step-2 edit. With --run-program the
	// program's beforeRefresh/afterRefresh hooks run during that refresh and write marker files into this directory,
	// which the step-2 validation checks for since the refresh's own output is not part of the validated events.
	markerDir := t.TempDir()

	integration.ProgramTest(t, &integration.ProgramTestOptions{
		Dir:          filepath.Join("nodejs", "step-1"),
		Dependencies: []string{"@pulumi/pulumi"},
		LocalProviders: []integration.LocalDependency{
			{Package: "testprovider", Path: testutil.TestProviderDir(t)},
		},
		Quick:                   true,
		RefreshCommandlineFlags: []string{"--run-program"},
		Env:                     []string{"REFRESH_HOOK_MARKER_DIR=" + markerDir},
		ExtraRuntimeValidation: func(t *testing.T, stack integration.RuntimeValidationStackInfo) {
			testutil.RequirePrinted(t, stack, "info", "beforeCreate was called with length = 10")
			testutil.RequirePrinted(t, stack, "info", "funComp was called with child")
			require.NoFileExists(t, filepath.Join(markerDir, "beforeRefresh.txt"))
			require.NoFileExists(t, filepath.Join(markerDir, "afterRefresh.txt"))
		},
		EditDirs: []integration.EditDir{{
			Additive: true,
			Dir:      filepath.Join("nodejs", "step-2"),
			ExtraRuntimeValidation: func(t *testing.T, stack integration.RuntimeValidationStackInfo) {
				testutil.RequirePrinted(t, stack, "info", "beforeDelete was called with length = 10")
				require.FileExists(t, filepath.Join(markerDir, "beforeRefresh.txt"))
				require.FileExists(t, filepath.Join(markerDir, "afterRefresh.txt"))
			},
		}},
	})
}

// Test that a transform can modify resource hooks
//
//nolint:paralleltest // ProgramTest calls t.Parallel()
func TestNodejsResourceHooksTransform(t *testing.T) {
	integration.ProgramTest(t, &integration.ProgramTestOptions{
		Dir:          "nodejs_transform",
		Dependencies: []string{"@pulumi/pulumi"},
		LocalProviders: []integration.LocalDependency{
			{Package: "testprovider", Path: testutil.TestProviderDir(t)},
		},
		Quick: true,
		ExtraRuntimeValidation: func(t *testing.T, stackInfo integration.RuntimeValidationStackInfo) {
			text := "fun was called with length = 10"
			found := false
			textComp := "fun_comp was called with child"
			foundComp := false
			textChild := "fun_child was called with length = 7"
			foundChild := false
			for _, event := range stackInfo.Events {
				if event.DiagnosticEvent != nil {
					if strings.Contains(event.DiagnosticEvent.Message, text) {
						found = true
					}
					if strings.Contains(event.DiagnosticEvent.Message, textComp) {
						foundComp = true
					}
					if strings.Contains(event.DiagnosticEvent.Message, textChild) {
						foundChild = true
					}
				}
			}
			b, err := json.Marshal(stackInfo.Events)
			require.NoError(t, err)
			require.True(t, found, "expected hook to print a message for the resource, got: %s", b)
			require.True(t, foundComp, "expected hook to print a message for the component, got: %s", b)
			require.True(t, foundChild, "expected hook to print a message for the component's child, got: %s", b)
		},
	})
}

// Test that hooks receives secrets as secret outputs
//
//nolint:paralleltest // ProgramTest calls t.Parallel()
func TestNodejsResourceHooksSecrets(t *testing.T) {
	integration.ProgramTest(t, &integration.ProgramTestOptions{
		Dir:          "nodejs_secret",
		Dependencies: []string{"@pulumi/pulumi"},
		LocalProviders: []integration.LocalDependency{
			{Package: "testprovider", Path: testutil.TestProviderDir(t)},
		},
		Quick: true,
		ExtraRuntimeValidation: func(t *testing.T, stack integration.RuntimeValidationStackInfo) {
			testutil.RequirePrinted(t, stack, "info", "hook called")
		},
	})
}
