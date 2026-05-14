// Copyright 2026, Pulumi Corporation.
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

package tests

import (
	"os"
	"path/filepath"

	"github.com/pulumi/pulumi/pkg/v3/engine"
	"github.com/pulumi/pulumi/pkg/v3/testing/pulumi-test-language/providers"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/config"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	"github.com/stretchr/testify/require"
)

func init() {
	LanguageTests["l2-resource-option-hooks-after-refresh"] = LanguageTest{
		Providers: []func() plugin.Provider{
			func() plugin.Provider { return &providers.SimpleProvider{} },
		},
		Runs: []TestRun{
			{
				Config: config.Map{
					config.MustMakeKey("l2-resource-option-hooks-after-refresh", "hookMarkerFile"): config.NewValue(
						"after-refresh-hook.marker",
					),
				},
				Assert: func(l *L, res AssertArgs) {
					RequireStackResource(l, res.Err, res.Changes)
					marker := filepath.Join(res.ProjectDirectory, "after-refresh-hook.marker")
					_, err := os.Stat(marker)
					require.Error(l, err,
						"afterRefresh hook must not run on initial create without refresh")
				},
			},
			{
				Config: config.Map{
					config.MustMakeKey("l2-resource-option-hooks-after-refresh", "hookMarkerFile"): config.NewValue(
						"after-refresh-hook.marker",
					),
				},
				UpdateOptions: engine.UpdateOptions{
					Refresh:        true,
					RefreshProgram: true,
				},
				Assert: func(l *L, res AssertArgs) {
					require.NoError(l, res.Err, "expected refresh-with-program update to succeed")
					marker := filepath.Join(res.ProjectDirectory, "after-refresh-hook.marker")
					_, err := os.Stat(marker)
					require.NoError(l, err,
						"expected afterRefresh hook to run when refresh runs the program")
				},
			},
		},
	}
}
