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

package lifecycletest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blang/semver"
	. "github.com/pulumi/pulumi/pkg/v3/engine" //nolint:revive
	lt "github.com/pulumi/pulumi/pkg/v3/engine/lifecycletest/framework"
	"github.com/pulumi/pulumi/pkg/v3/resource/deploy"
	"github.com/pulumi/pulumi/pkg/v3/resource/deploy/deploytest"
	"github.com/pulumi/pulumi/sdk/v3/go/common/diag"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/common/util/result"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
)

// Refresh hook behavior contract:
//   - The hook identifiers are BeforeRefresh and AfterRefresh in the engine, and beforeRefresh / afterRefresh in SDK
//     resource options.
//   - The engine triggers them only for program-run refreshes, such as `pulumi refresh --run-program` and
//     RefreshProgram update flows. Classic refresh does not run the program, so callbacks are not registered and
//     persisted hook names must not be invoked.
//   - BeforeRefresh runs after the provider has been resolved and before provider Read. Its payload uses the existing
//     ResourceHookRequest shape. Old values come from checkpoint state; new inputs, outputs, and options are nil
//     because refreshed state is not available yet.
//   - AfterRefresh runs after the provider Read returns and the refreshed state (or deletion result) has been applied
//     to the refresh step, but before the refresh step completes. Old values come from checkpoint state; new values
//     come from the refreshed state. If refresh determines the resource was deleted, id is the checkpoint ID and new
//     inputs and outputs are nil.
//   - Hooks are invoked synchronously from the engine's perspective and may run asynchronous SDK callbacks behind the
//     callback server. Multiple hooks of the same type run in configured order. When both are bound, BeforeRefresh
//     hooks run, then Read, then AfterRefresh hooks.
//   - BeforeRefresh follows before-hook error semantics: failures fail the refresh, skip later before hooks, and skip
//     provider Read and AfterRefresh hooks.
//   - AfterRefresh follows after-hook error semantics: failures emit warnings, do not fail the refresh, and do not
//     stop later after hooks from running.
//   - Hooks cannot mutate the refreshed state, provider response, diff, or plan. Refresh-specific fields such as diff,
//     deleted status, provider status, and init errors are intentionally out of scope for this hook payload.
//   - Existing resources with no refresh hooks, old snapshots, and existing create/update/delete/error hooks retain
//     their current behavior.

// By default hooks do not run on dry runs. Using the `OnDryRun` option makes them run on dry run.
func TestResourceHookDryRun(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{}, nil
		}),
	}

	hookTrueCalledOnDryRun := false
	hookTrueCalled := false
	hookFalseCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(info plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		// Create hook that runs on a dry run (and non-dry run)
		funTrue := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			if info.DryRun {
				hookTrueCalledOnDryRun = true
			} else {
				hookTrueCalled = true
			}
			return nil
		}
		myHookTrue, err := deploytest.NewHook(monitor, callbacks, "myHookTrue", funTrue, true)
		require.NoError(t, err)

		// Create hook that does not run on a dry run
		funFalse := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			if info.DryRun {
				require.Fail(t, "The hook should not have been called")
			} else {
				hookFalseCalled = true
			}
			return nil
		}
		myHookFalse, err := deploytest.NewHook(monitor, callbacks, "myHookFalse", funFalse, false)
		require.NoError(t, err)

		// Register a resource with both hooks
		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterCreate: []*deploytest.ResourceHook{myHookTrue, myHookFalse},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	p.Steps = []lt.TestStep{{Op: Update}}
	snap := p.Run(t, nil)

	require.True(t, hookTrueCalledOnDryRun, "hook true should have been called on dry run")
	require.True(t, hookTrueCalled, "hook true should have been called")
	require.True(t, hookFalseCalled, "hook false should have been called")
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
}

func TestResourceHooksAfterCreate(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CheckF: func(context.Context, plugin.CheckRequest) (plugin.CheckResponse, error) {
					return plugin.CheckResponse{
						Properties: resource.NewPropertyMapFromMap(map[string]any{
							"a": "A",
							"c": "C",
						}),
					}, nil
				},
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					props := resource.NewPropertyMapFromMap(map[string]any{
						"a": "A",
						"b": "B",
						"c": "C",
					})
					return plugin.CreateResponse{
						ID:         id,
						Properties: props,
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(info plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Equal(t, map[string]any{"a": "A", "c": "C"}, newInputs.Mappable(), "receives the checked inputs")
			require.Nil(t, oldInputs, "there are no old inputs for creates")
			require.Equal(t, map[string]any{"a": "A", "b": "B", "c": "C"}, newOutputs.Mappable())
			require.Nil(t, oldOutputs, "there are no old outputs for creates")
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterCreate: []*deploytest.ResourceHook{myHook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	p.Steps = []lt.TestStep{{Op: Update}}
	snap := p.Run(t, nil)

	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
}

func TestResourceHooksAfterRefreshRunProgram(t *testing.T) {
	t.Parallel()

	createInputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	createOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	refreshedInputs := resource.NewPropertyMapFromMap(map[string]any{"input": "new-input"})
	refreshedOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "new-output"})

	var operations []string
	var firstHookCalls, secondHookCalls int

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: createOutputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					operations = append(operations, "read")
					require.Equal(t, createInputs, req.Inputs)
					require.Equal(t, createOutputs, req.State)
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  refreshedInputs,
							Outputs: refreshedOutputs,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		firstHook, err := deploytest.NewHook(monitor, callbacks, "firstAfterRefresh", func(
			_ context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			oldOptions *pulumirpc.ResourceOptions, newOptions *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			operations = append(operations, "first-hook")
			firstHookCalls++
			require.Equal(t, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"), urn)
			require.Equal(t, resource.ID("res-id"), id)
			require.Equal(t, "resA", name)
			require.Equal(t, tokens.Type("pkgA:m:typA"), typ)
			require.NotNil(t, oldOptions)
			require.NotNil(t, newOptions)
			require.Equal(t, createInputs.Mappable(), oldInputs.Mappable())
			require.Equal(t, refreshedInputs.Mappable(), newInputs.Mappable())
			require.Equal(t, createOutputs.Mappable(), oldOutputs.Mappable())
			require.Equal(t, refreshedOutputs.Mappable(), newOutputs.Mappable())
			return nil
		}, true)
		require.NoError(t, err)

		secondHook, err := deploytest.NewHook(monitor, callbacks, "secondAfterRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			operations = append(operations, "second-hook")
			secondHookCalls++
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: createInputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterRefresh: []*deploytest.ResourceHook{firstHook, secondHook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Zero(t, firstHookCalls)
	require.Zero(t, secondHookCalls)

	operations = nil
	snap, err = lt.TestOp(RefreshV2).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Equal(t, []string{"read", "first-hook", "second-hook"}, operations)
	require.Equal(t, 1, firstHookCalls)
	require.Equal(t, 1, secondHookCalls)
	require.Equal(t, refreshedInputs, snap.Resources[1].Inputs)
	require.Equal(t, refreshedOutputs, snap.Resources[1].Outputs)
}

func TestResourceHooksAfterRefreshClassicRefreshSkipsUnregisteredHooks(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	refreshedOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "new-output"})

	var hookCalled bool
	var readCalled bool

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					readCalled = true
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  req.Inputs,
							Outputs: refreshedOutputs,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		hook, err := deploytest.NewHook(monitor, callbacks, "afterRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookCalled = true
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterRefresh: []*deploytest.ResourceHook{hook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.False(t, hookCalled)

	snap, err = lt.TestOp(Refresh).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.True(t, readCalled)
	require.False(t, hookCalled)
	require.Equal(t, refreshedOutputs, snap.Resources[1].Outputs)
}

func TestResourceHooksAfterRefreshErrorWarnsAndContinues(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "value"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "value"})
	var hookOrder []string

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  req.Inputs,
							Outputs: req.State,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		badHook, err := deploytest.NewHook(monitor, callbacks, "badAfterRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookOrder = append(hookOrder, "bad")
			return errors.New("bad after refresh")
		}, true)
		require.NoError(t, err)

		goodHook, err := deploytest.NewHook(monitor, callbacks, "goodAfterRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookOrder = append(hookOrder, "good")
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterRefresh: []*deploytest.ResourceHook{badHook, goodHook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)

	validate := func(_ workspace.Project, _ deploy.Target, _ JournalEntries, events []Event, err error) error {
		require.NoError(t, err)
		var sawWarning bool
		for _, event := range events {
			if event.Type == DiagEvent {
				payload := event.Payload().(DiagEventPayload)
				if payload.Severity == diag.Warning &&
					payload.URN.Name() == "resA" &&
					strings.Contains(payload.Message, "after hook \"badAfterRefresh\" failed: bad after refresh") {
					sawWarning = true
				}
			}
		}
		require.True(t, sawWarning, "expected warning for failed after refresh hook")
		return nil
	}

	snap, err = lt.TestOp(RefreshV2).
		RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, validate, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Equal(t, []string{"bad", "good"}, hookOrder)
}

func TestResourceHooksAfterRefreshDeletedResource(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	var hookCalled bool

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{ID: ""},
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		hook, err := deploytest.NewHook(monitor, callbacks, "afterRefreshDeleted", func(
			_ context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions, newOptions *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"), urn)
			require.Equal(t, resource.ID("res-id"), id)
			require.Equal(t, "resA", name)
			require.Equal(t, tokens.Type("pkgA:m:typA"), typ)
			require.Nil(t, newOptions)
			require.Equal(t, inputs.Mappable(), oldInputs.Mappable())
			require.Nil(t, newInputs)
			require.Equal(t, outputs.Mappable(), oldOutputs.Mappable())
			require.Nil(t, newOutputs)
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterRefresh: []*deploytest.ResourceHook{hook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)

	snap, err = lt.TestOp(RefreshV2).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 1)
}

func TestResourceHooksBeforeRefreshRunProgram(t *testing.T) {
	t.Parallel()

	createInputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	createOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	refreshedInputs := resource.NewPropertyMapFromMap(map[string]any{"input": "new-input"})
	refreshedOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "new-output"})

	var operations []string
	var firstHookCalls, secondHookCalls int

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: createOutputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					operations = append(operations, "read")
					require.Equal(t, createInputs, req.Inputs)
					require.Equal(t, createOutputs, req.State)
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  refreshedInputs,
							Outputs: refreshedOutputs,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		firstHook, err := deploytest.NewHook(monitor, callbacks, "firstBeforeRefresh", func(
			_ context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			oldOptions *pulumirpc.ResourceOptions, newOptions *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			operations = append(operations, "first-hook")
			firstHookCalls++
			require.Equal(t, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"), urn)
			require.Equal(t, resource.ID("res-id"), id)
			require.Equal(t, "resA", name)
			require.Equal(t, tokens.Type("pkgA:m:typA"), typ)
			require.NotNil(t, oldOptions)
			require.Nil(t, newOptions)
			require.Equal(t, createInputs.Mappable(), oldInputs.Mappable())
			require.Nil(t, newInputs)
			require.Equal(t, createOutputs.Mappable(), oldOutputs.Mappable())
			require.Nil(t, newOutputs)
			return nil
		}, true)
		require.NoError(t, err)

		secondHook, err := deploytest.NewHook(monitor, callbacks, "secondBeforeRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			operations = append(operations, "second-hook")
			secondHookCalls++
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: createInputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeRefresh: []*deploytest.ResourceHook{firstHook, secondHook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Zero(t, firstHookCalls)
	require.Zero(t, secondHookCalls)

	operations = nil
	snap, err = lt.TestOp(RefreshV2).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Equal(t, []string{"first-hook", "second-hook", "read"}, operations)
	require.Equal(t, 1, firstHookCalls)
	require.Equal(t, 1, secondHookCalls)
	require.Equal(t, refreshedInputs, snap.Resources[1].Inputs)
	require.Equal(t, refreshedOutputs, snap.Resources[1].Outputs)
}

func TestResourceHooksBeforeRefreshClassicRefreshSkipsUnregisteredHooks(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	refreshedOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "new-output"})

	var hookCalled bool
	var readCalled bool

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					readCalled = true
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  req.Inputs,
							Outputs: refreshedOutputs,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		hook, err := deploytest.NewHook(monitor, callbacks, "beforeRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookCalled = true
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeRefresh: []*deploytest.ResourceHook{hook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.False(t, hookCalled)

	snap, err = lt.TestOp(Refresh).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.True(t, readCalled)
	require.False(t, hookCalled)
	require.Equal(t, refreshedOutputs, snap.Resources[1].Outputs)
}

func TestResourceHooksBeforeRefreshErrorFailsAndSkipsRead(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "value"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "value"})
	var hookOrder []string
	var readCalled bool
	isRefresh := false

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					readCalled = true
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  req.Inputs,
							Outputs: req.State,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		badHook, err := deploytest.NewHook(monitor, callbacks, "badBeforeRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookOrder = append(hookOrder, "bad")
			return errors.New("bad before refresh")
		}, true)
		require.NoError(t, err)

		laterHook, err := deploytest.NewHook(monitor, callbacks, "laterBeforeRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			hookOrder = append(hookOrder, "later")
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeRefresh: []*deploytest.ResourceHook{badHook, laterHook},
			},
		})
		if isRefresh {
			require.Error(t, err)
			return err
		}
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)

	isRefresh = true
	snap, err = lt.TestOp(RefreshV2).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.True(t, result.IsBail(err))
	require.ErrorContains(t, err, "before hook \"badBeforeRefresh\" failed: bad before refresh")
	require.NotNil(t, snap)
	require.Equal(t, []string{"bad"}, hookOrder)
	require.False(t, readCalled)
	require.Equal(t, outputs, snap.Resources[1].Outputs)
}

func TestResourceHooksBeforeAndAfterRefreshOrder(t *testing.T) {
	t.Parallel()

	inputs := resource.NewPropertyMapFromMap(map[string]any{"input": "old-input"})
	outputs := resource.NewPropertyMapFromMap(map[string]any{"output": "old-output"})
	refreshedInputs := resource.NewPropertyMapFromMap(map[string]any{"input": "new-input"})
	refreshedOutputs := resource.NewPropertyMapFromMap(map[string]any{"output": "new-output"})

	var operations []string

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					return plugin.CreateResponse{
						ID:         resource.ID("res-id"),
						Properties: outputs,
						Status:     resource.StatusOK,
					}, nil
				},
				ReadF: func(_ context.Context, req plugin.ReadRequest) (plugin.ReadResponse, error) {
					operations = append(operations, "read")
					return plugin.ReadResponse{
						ReadResult: plugin.ReadResult{
							ID:      req.ID,
							Inputs:  refreshedInputs,
							Outputs: refreshedOutputs,
						},
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		beforeHook, err := deploytest.NewHook(monitor, callbacks, "beforeRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			operations = append(operations, "before")
			return nil
		}, true)
		require.NoError(t, err)

		afterHook, err := deploytest.NewHook(monitor, callbacks, "afterRefresh", func(
			_ context.Context, _ resource.URN, _ resource.ID, _ string, _ tokens.Type,
			_ *pulumirpc.ResourceOptions, _ *pulumirpc.ResourceOptions,
			_, _, _, _ resource.PropertyMap,
		) error {
			operations = append(operations, "after")
			return nil
		}, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeRefresh: []*deploytest.ResourceHook{beforeHook},
				AfterRefresh:  []*deploytest.ResourceHook{afterHook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)

	operations = nil
	snap, err = lt.TestOp(RefreshV2).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Equal(t, []string{"before", "read", "after"}, operations)
	require.Equal(t, refreshedInputs, snap.Resources[1].Inputs)
	require.Equal(t, refreshedOutputs, snap.Resources[1].Outputs)
}

func TestResourceHooks_OptionsAreSent(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					return plugin.CreateResponse{
						ID:         id,
						Properties: req.Properties,
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		parent, err := monitor.RegisterResource("pkgA:m:parent", "parent", false, deploytest.ResourceOptions{})
		require.NoError(t, err)

		hook, err := deploytest.NewHook(
			monitor, callbacks, "myHook",
			func(_ context.Context, urn resource.URN, _ resource.ID, name string, typ tokens.Type,
				oldOptions *pulumirpc.ResourceOptions,
				newOptions *pulumirpc.ResourceOptions,
				newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
			) error {
				hookCalled = true
				require.Equal(t, resource.URN("urn:pulumi:test::test::pkgA:m:parent$pkgA:m:typA::resA"), urn)

				require.Nil(t, oldOptions)
				require.NotNil(t, newOptions)
				require.Equal(t, string(parent.URN), newOptions.Parent)
				require.NotNil(t, newOptions.Protect)
				require.True(t, newOptions.GetProtect())
				require.NotNil(t, newOptions.RetainOnDelete)
				require.True(t, newOptions.GetRetainOnDelete())
				require.ElementsMatch(t, []string{string(parent.URN)}, newOptions.DependsOn)
				require.Equal(t, []string{"a"}, newOptions.IgnoreChanges)
				require.Equal(t, []string{"b"}, newOptions.ReplaceOnChanges)
				require.Equal(t, []string{"secret"}, newOptions.AdditionalSecretOutputs)
				require.NotNil(t, newOptions.Hooks)
				require.Equal(t, []string{"myHook"}, newOptions.Hooks.BeforeCreate)
				return nil
			},
			true,
		)
		require.NoError(t, err)

		protect := true
		retain := true
		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Parent:           parent.URN,
			Protect:          &protect,
			Dependencies:     []resource.URN{parent.URN},
			Inputs:           resource.NewPropertyMapFromMap(map[string]any{"a": "A", "b": "B"}),
			IgnoreChanges:    []string{"a"},
			ReplaceOnChanges: []string{"b"},
			RetainOnDelete:   &retain,
			AdditionalSecretOutputs: []resource.PropertyKey{
				resource.PropertyKey("secret"),
			},
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeCreate: []*deploytest.ResourceHook{hook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	p.Steps = []lt.TestStep{{Op: Update}}
	snap := p.Run(t, nil)

	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 3)
}

func TestResourceHooks_OldAndNewOptionsAreSentOnUpdate(t *testing.T) {
	t.Parallel()

	isUpdate := false
	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		hook, err := deploytest.NewHook(
			monitor, callbacks, "myHook",
			func(_ context.Context, urn resource.URN, _ resource.ID, _ string, _ tokens.Type,
				oldOptions *pulumirpc.ResourceOptions,
				newOptions *pulumirpc.ResourceOptions,
				_, _, _, _ resource.PropertyMap,
			) error {
				hookCalled = true
				require.Equal(t, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"), urn)
				require.NotNil(t, oldOptions)
				require.NotNil(t, newOptions)
				require.NotNil(t, oldOptions.Protect)
				require.NotNil(t, newOptions.Protect)
				require.True(t, oldOptions.GetProtect())
				require.False(t, newOptions.GetProtect())
				require.Equal(t, []string{"old"}, oldOptions.IgnoreChanges)
				require.Equal(t, []string{"new"}, newOptions.IgnoreChanges)
				return nil
			},
			true,
		)
		require.NoError(t, err)

		protect := !isUpdate
		ignore := []string{"old"}
		if isUpdate {
			ignore = []string{"new"}
		}
		inputs := resource.NewPropertyMapFromMap(map[string]any{"v": "a"})
		if isUpdate {
			inputs = resource.NewPropertyMapFromMap(map[string]any{"v": "b"})
		}
		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", false, deploytest.ResourceOptions{
			Protect:       &protect,
			Inputs:        inputs,
			IgnoreChanges: ignore,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeUpdate: []*deploytest.ResourceHook{hook},
			},
		})
		require.NoError(t, err)
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF, SkipDisplayTests: true},
	}
	project := p.GetProject()

	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.False(t, hookCalled)

	isUpdate = true
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.True(t, hookCalled)
}

// Before hooks that return an error cause the step to fail.
func TestResourceHookBeforeCreateError(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Equal(t, map[string]any{"a": "A"}, newInputs.Mappable())
			require.Nil(t, oldInputs)
			require.Nil(t, oldOutputs)
			require.Nil(t, newOutputs)
			return errors.New("Oh no")
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		_, _ = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeCreate: []*deploytest.ResourceHook{myHook},
			},
		})
		require.Fail(t, "RegisterResource should not return")
		return nil
	})
	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	p.Steps = []lt.TestStep{{
		Op:            Update,
		SkipPreview:   true,
		ExpectFailure: true,
		Validate: func(project workspace.Project, target deploy.Target, entries JournalEntries,
			evts []Event, err error,
		) error {
			sawFailure := false
			for _, evt := range evts {
				if evt.Type == DiagEvent {
					e := evt.Payload().(DiagEventPayload)
					sawFailure = strings.Contains(e.Message, "hook \"myHook\" failed: Oh no") &&
						e.Severity == diag.Error && e.URN.Name() == "resA"
					if sawFailure {
						break
					}
				}
			}

			require.True(t, sawFailure, "There should be an error diagnostic for `resAB`")
			return err
		},
	}}
	snap := p.Run(t, nil)
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 1)
}

func TestResourceHookAfterDelete(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					return plugin.CreateResponse{
						ID:         id,
						Properties: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	createResource := true
	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Nil(t, newInputs, "deletes have no new inputs")
			require.Equal(t, map[string]any{"a": "A"}, oldInputs.Mappable(), "reveives the old inputs")
			require.Nil(t, newOutputs, "deletes have no new outputs")
			require.Equal(t, map[string]any{"a": "A"}, oldOutputs.Mappable(), "receives the old outputs")
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		if createResource {
			_, err := monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
				Inputs: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
				ResourceHookBindings: deploytest.ResourceHookBindings{
					AfterDelete: []*deploytest.ResourceHook{myHook},
				},
			})
			require.NoError(t, err)
		}

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// Now run an update without the resource, its delete hook should be called.
	createResource = false
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 0)
}

func TestResourceHookComponentAfterDelete(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				ConstructF: func(
					_ context.Context, req plugin.ConstructRequest, monitor *deploytest.ResourceMonitor,
				) (plugin.ConstructResponse, error) {
					// Copy the hooks from the construct options onto the resource options.
					binding := deploytest.ResourceHookBindings{}
					for _, h := range req.Options.ResourceHooks[resource.BeforeCreate] {
						binding.BeforeCreate = append(binding.BeforeCreate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterCreate] {
						binding.AfterCreate = append(binding.AfterCreate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.BeforeUpdate] {
						binding.BeforeUpdate = append(binding.BeforeUpdate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterUpdate] {
						binding.AfterUpdate = append(binding.AfterUpdate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.BeforeDelete] {
						binding.BeforeDelete = append(binding.BeforeDelete, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterDelete] {
						binding.AfterDelete = append(binding.AfterDelete, &deploytest.ResourceHook{Name: h})
					}
					opts := deploytest.ResourceOptions{
						ResourceHookBindings: binding,
						Inputs:               req.Inputs,
					}
					res, err := monitor.RegisterResource("pkgA:m:typB", req.Name, false, opts)
					require.NoError(t, err)
					outs := resource.NewPropertyMapFromMap(map[string]any{"outA": "outA"})
					err = monitor.RegisterResourceOutputs(res.URN, outs)
					require.NoError(t, err)
					return plugin.ConstructResponse{
						URN:     res.URN,
						Outputs: outs,
					}, nil
				},
			}, nil
		}),
	}

	createResource := true
	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typB::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typB"))
			require.Nil(t, newInputs, "deletes have no new inputs")
			// Note that receiving the oldInputs is SDK specific.
			// In our "SDK" for this test, `ConstructF` above passes inputs through to the resource.
			// However for example the Go SDK does not pass through inputs in RegisterComponentResource.
			require.Equal(t, map[string]any{"a": "A"}, oldInputs.Mappable(), "reveives the old inputs")
			require.Nil(t, newOutputs, "deletes have no new outputs")
			require.Equal(t, map[string]any{"outA": "outA"}, oldOutputs.Mappable(), "receives the old outputs")
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		if createResource {
			_, err := monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
				Remote: true,
				Inputs: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
				ResourceHookBindings: deploytest.ResourceHookBindings{
					AfterDelete: []*deploytest.ResourceHook{myHook},
				},
			})
			require.NoError(t, err)
		}

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// Now run an update without the resource, its delete hook should be called.
	createResource = false
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 0)
}

func TestResourceHookBeforeDeleteError(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					return plugin.CreateResponse{
						ID: id,
						Properties: resource.NewPropertyMapFromMap(map[string]any{
							"a": "A",
						}),
						Status: resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	createResource := true
	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Nil(t, newInputs, "deletes have no new inputs")
			require.Equal(t, map[string]any{"a": "A"}, oldInputs.Mappable(), "receives old inputs")
			require.Nil(t, newOutputs, "deletes have no new outputs")
			require.Equal(t, map[string]any{"a": "A"}, oldOutputs.Mappable(), "receives old outputs")
			return errors.New("Oh no")
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		if createResource {
			_, err := monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
				Inputs: resource.NewPropertyMapFromMap(map[string]any{"a": "A"}),
				ResourceHookBindings: deploytest.ResourceHookBindings{
					BeforeDelete: []*deploytest.ResourceHook{myHook},
				},
			})
			require.NoError(t, err)
		}

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// Now run an update without the resource, the beforeDelete hook should be called and prevent deletion
	createResource = false
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.True(t, result.IsBail(err))
	require.ErrorContains(t, err, "hook \"myHook\" failed: Oh no")
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
}

// Test that we run a BeforeUpdate hook that's coming in on the *new* state, but
// pass the values of the *old* state to the hook callback.
func TestResourceHookBeforeUpdate(t *testing.T) {
	t.Parallel()

	createOutputs := resource.NewPropertyMapFromMap(map[string]any{
		"foo":  "bar",
		"frob": "baz",
		"baz":  24,
	})
	updateOutputs := resource.NewPropertyMapFromMap(map[string]any{
		"foo":  "bar",
		"frob": "updated",
		"baz":  24,
	})

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					return plugin.CreateResponse{
						ID:         id,
						Properties: createOutputs,
						Status:     resource.StatusOK,
					}, nil
				},
				UpdateF: func(_ context.Context, req plugin.UpdateRequest) (plugin.UpdateResponse, error) {
					return plugin.UpdateResponse{
						Properties: updateOutputs,
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	isUpdate := false
	hookCalled := false
	inputs := resource.NewPropertyMapFromMap(map[string]any{
		"foo":  "bar",
		"frob": "baz",
	})

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		// We create the resource with this hook as a `beforeUpdate` hook, and
		// then update the resource to use a different hook. We expect this hook
		// to not be called during the update.
		shouldNotBeCalled := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Fail(t, "Hook should not be called")
			return nil
		}
		shouldNotBeCalledHook, err := deploytest.NewHook(monitor, callbacks, "shouldNotBeCalled", shouldNotBeCalled, true)
		require.NoError(t, err)

		shouldBeCalled := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Equal(t, map[string]any{
				"foo":  "bar",
				"frob": "updated",
			}, newInputs.Mappable(), "Hook receieves the new inputs")
			require.Equal(t, map[string]any{
				"foo":  "bar",
				"frob": "baz",
			}, oldInputs.Mappable(), "Hook receieves the old inputs")
			require.Equal(t, map[string]any{
				"foo":  "bar",
				"frob": "baz",
				"baz":  float64(24),
			}, oldOutputs.Mappable(), "Hook receieves the old outputs")
			require.Nil(t, newOutputs, "there are no new outputs for before update hooks")
			return nil
		}
		shouldBeCalledHook, err := deploytest.NewHook(monitor, callbacks, "shouldBeCalled", shouldBeCalled, true)
		require.NoError(t, err)

		// On the first run through the program, we'll register `shouldNotBeCalledHook` as a BeforeUpdate hook
		// for the resource.
		hooks := []*deploytest.ResourceHook{shouldNotBeCalledHook}
		if isUpdate {
			// On the second run through, we switch to another hook. We expect this hook to be called during
			// the update.
			hooks = []*deploytest.ResourceHook{shouldBeCalledHook}
		}

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeUpdate: hooks,
			},
		})
		require.NoError(t, err)

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// change the inputs
	inputs = resource.NewPropertyMapFromMap(map[string]any{
		"foo":  "bar",
		"frob": "updated",
	})
	// and use the new hook
	isUpdate = true
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.True(t, hookCalled)
}

func TestResourceHookBeforeUpdateError(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				CreateF: func(_ context.Context, req plugin.CreateRequest) (plugin.CreateResponse, error) {
					id := resource.ID("")
					if !req.Preview {
						id = resource.ID("created-id-" + req.URN.Name())
					}
					return plugin.CreateResponse{
						ID:         id,
						Properties: req.Properties,
						Status:     resource.StatusOK,
					}, nil
				},
				UpdateF: func(_ context.Context, req plugin.UpdateRequest) (plugin.UpdateResponse, error) {
					return plugin.UpdateResponse{
						Properties: req.NewInputs,
						Status:     resource.StatusOK,
					}, nil
				},
			}, nil
		}),
	}

	isUpdate := false
	inputs := resource.NewPropertyMapFromMap(map[string]any{
		"foo": "bar",
	})

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		hookFun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			require.Equal(t, map[string]any{"foo": "updated"}, newInputs.Mappable(), "receives new inputs")
			require.Equal(t, map[string]any{"foo": "bar"}, oldInputs.Mappable(), "receives old inputs")
			require.Equal(t, map[string]any{"foo": "bar"}, oldOutputs.Mappable(), "receives old outputs")
			require.Nil(t, newOutputs, "there are no new outputs")
			return errors.New("this hook returns an error")
		}
		hook, err := deploytest.NewHook(monitor, callbacks, "hook", hookFun, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Inputs: inputs,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeUpdate: []*deploytest.ResourceHook{hook},
			},
		})

		if isUpdate {
			require.Fail(t, "RegisterResource should not return")
			return err
		}

		require.NoError(t, err)
		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)

		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")

	// change the inputs
	inputs = resource.NewPropertyMapFromMap(map[string]any{
		"foo": "updated",
	})
	isUpdate = true
	snap, err = lt.TestOp(Update).RunStep(project, p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1")
	require.True(t, result.IsBail(err))
	require.ErrorContains(t, err, "before hook \"hook\" failed: this hook returns an error")
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.Equal(t, snap.Resources[1].Outputs.Mappable(), map[string]any{
		"foo": "bar",
	}, "the resource was not updated")
}

func TestResourceHookDeleteCalledOnDestroyRunProgram(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterDelete: []*deploytest.ResourceHook{myHook},
			},
		})
		require.NoError(t, err)

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// Run a destroy with the program
	snap, err = lt.TestOp(DestroyV2).RunStep(
		p.GetProject(), p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1",
	)
	require.NoError(t, err)
	require.True(t, hookCalled)
	require.Len(t, snap.Resources, 0)
}

func TestResourceHookDeleteErrorWhenNoRunProgram(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			hookCalled = true
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typA"))
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			ResourceHookBindings: deploytest.ResourceHookBindings{
				BeforeDelete: []*deploytest.ResourceHook{myHook},
			},
		})
		require.NoError(t, err)

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}
	project := p.GetProject()

	// Run an update to create the resource
	snap, err := lt.TestOp(Update).RunStep(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil, "0")
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)

	// Run a destroy without the program
	snap, err = lt.TestOp(Destroy).RunStep(
		p.GetProject(), p.GetTarget(t, snap), p.Options, false, p.BackendClient, nil, "1",
	)
	require.ErrorContains(t, err, "You must run with the `--run-program` flag to use delete hooks during destroy.")
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.False(t, hookCalled)
}

func TestResourceHookComponent(t *testing.T) {
	t.Parallel()

	hookCalled := false

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{
				ConstructF: func(
					_ context.Context, req plugin.ConstructRequest, monitor *deploytest.ResourceMonitor,
				) (plugin.ConstructResponse, error) {
					// Copy the hooks from the construct options onto the resource options.
					binding := deploytest.ResourceHookBindings{}
					for _, h := range req.Options.ResourceHooks[resource.BeforeCreate] {
						binding.BeforeCreate = append(binding.BeforeCreate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterCreate] {
						binding.AfterCreate = append(binding.AfterCreate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.BeforeUpdate] {
						binding.BeforeUpdate = append(binding.BeforeUpdate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterUpdate] {
						binding.AfterUpdate = append(binding.AfterUpdate, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.BeforeDelete] {
						binding.BeforeDelete = append(binding.BeforeDelete, &deploytest.ResourceHook{Name: h})
					}
					for _, h := range req.Options.ResourceHooks[resource.AfterDelete] {
						binding.AfterDelete = append(binding.AfterDelete, &deploytest.ResourceHook{Name: h})
					}
					opts := deploytest.ResourceOptions{ResourceHookBindings: binding}
					res, err := monitor.RegisterResource("pkgA:m:typB", req.Name, false, opts)
					require.NoError(t, err)
					outs := resource.PropertyMap{}
					err = monitor.RegisterResourceOutputs(res.URN, outs)
					require.NoError(t, err)
					return plugin.ConstructResponse{
						URN:     res.URN,
						Outputs: outs,
					}, nil
				},
			}, nil
		}),
	}

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)
		defer func() { require.NoError(t, callbacks.Close()) }()

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typB::resA"))
			require.Equal(t, name, "resA")
			require.Equal(t, typ, tokens.Type("pkgA:m:typB"))
			hookCalled = true
			return nil
		}
		myHook, err := deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", false, deploytest.ResourceOptions{
			Remote: true,
			ResourceHookBindings: deploytest.ResourceHookBindings{
				AfterCreate: []*deploytest.ResourceHook{
					myHook,
				},
			},
		})
		require.NoError(t, err)

		err = monitor.SignalAndWaitForShutdown(context.Background()) //nolint:usetesting // the engine outlives t.Context
		require.NoError(t, err)

		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}

	project := p.GetProject()

	snap, err := lt.TestOp(Update).Run(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil)
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.True(t, hookCalled)
}

func TestResourceHookTransform(t *testing.T) {
	t.Parallel()

	loaders := []*deploytest.ProviderLoader{
		deploytest.NewProviderLoader("pkgA", semver.MustParse("1.0.0"), func() (plugin.Provider, error) {
			return &deploytest.Provider{}, nil
		}),
	}

	hookCalled := false

	programF := deploytest.NewLanguageRuntimeF(func(_ plugin.RunInfo, monitor *deploytest.ResourceMonitor) error {
		callbacks, err := deploytest.NewCallbacksServer()
		require.NoError(t, err)

		fun := func(ctx context.Context, urn resource.URN, id resource.ID, name string, typ tokens.Type,
			_ *pulumirpc.ResourceOptions,
			_ *pulumirpc.ResourceOptions,
			newInputs, oldInputs, newOutputs, oldOutputs resource.PropertyMap,
		) error {
			require.Equal(t, urn, resource.URN("urn:pulumi:test::test::pkgA:m:typA::resA"))
			hookCalled = true
			return nil
		}

		_, err = deploytest.NewHook(monitor, callbacks, "myHook", fun, true)
		require.NoError(t, err)

		// Setup a transform that adds a `BeforeCreate` hook to the resource.
		transform, err := callbacks.Allocate(
			TransformFunction(func(name, typ string, custom bool, parent string,
				props resource.PropertyMap, opts *pulumirpc.TransformResourceOptions,
			) (resource.PropertyMap, *pulumirpc.TransformResourceOptions, error) {
				opts.Hooks = &pulumirpc.RegisterResourceRequest_ResourceHooksBinding{
					BeforeCreate: []string{"myHook"},
				}

				return props, opts, nil
			}),
		)
		require.NoError(t, err)

		_, err = monitor.RegisterResource("pkgA:m:typA", "resA", true, deploytest.ResourceOptions{
			Transforms: []*pulumirpc.Callback{transform},
		})
		require.NoError(t, err)
		return nil
	})

	hostF := deploytest.NewPluginHostF(nil, nil, programF, loaders...)

	p := &lt.TestPlan{
		Options: lt.TestUpdateOptions{T: t, HostF: hostF},
	}

	project := p.GetProject()

	snap, err := lt.TestOp(Update).Run(project, p.GetTarget(t, nil), p.Options, false, p.BackendClient, nil)
	require.NoError(t, err)
	require.NotNil(t, snap)
	require.Len(t, snap.Resources, 2)
	require.Equal(t, snap.Resources[0].URN.Name(), "default")
	require.Equal(t, snap.Resources[1].URN.Name(), "resA")
	require.True(t, hookCalled)
}
