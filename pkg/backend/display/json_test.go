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

package display

import (
	"testing"

	"github.com/pulumi/pulumi/pkg/v3/engine"
	"github.com/pulumi/pulumi/pkg/v3/resource/deploy"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/stretchr/testify/require"
)

func TestGetPreviewMetadataStepSerializesAfterRefreshResourceHooks(t *testing.T) {
	t.Parallel()

	stackName, err := tokens.ParseStackName("stack")
	require.NoError(t, err)
	urn := resource.NewURN(stackName.Q(), "proj", "parent", "simple:index:Resource", "res")
	st := &resource.State{
		URN:    urn,
		Type:   tokens.Type("simple:index:Resource"),
		Custom: true,
		ResourceHooks: map[resource.HookType][]string{
			resource.AfterRefresh: {"afterRefHook"},
		},
	}
	m := engine.StepEventMetadata{
		Op:   deploy.OpCreate,
		URN:  urn,
		Type: "simple:index:Resource",
		New:  &engine.StepEventStateMetadata{State: st},
	}
	step := getPreviewMetadataStep(m, Options{})
	require.NotNil(t, step.NewState)
	require.Contains(t, step.NewState.ResourceHooks, resource.AfterRefresh)
	require.Equal(t, []string{"afterRefHook"}, step.NewState.ResourceHooks[resource.AfterRefresh])
}
