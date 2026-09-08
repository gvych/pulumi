// Copyright 2025, Pulumi Corporation.  All rights reserved.

import * as assert from "assert";
import * as fs from "fs";
import * as path from "path";
import { log, ResourceHook, ResourceHookArgs } from "@pulumi/pulumi";
import { Random, Component } from "./random";

// Refresh hooks only run during `pulumi refresh --run-program`, whose output is not available to the test's runtime
// validation, so the hooks also drop marker files that the test can check for after the refresh has run.
const markerDir = process.env["REFRESH_HOOK_MARKER_DIR"] ?? process.cwd();


function beforeCreate(args: ResourceHookArgs) {
    log.info(`beforeCreate was called with length = ${args.newInputs["length"]}`);
    assert.strictEqual(args.name, "res")
    assert.strictEqual(args.type, "testprovider:index:Random")
}

const beforeCreateHook = new ResourceHook("beforeCreate", beforeCreate);

function beforeDelete(args: ResourceHookArgs) {
    log.info(`beforeDelete was called with length = ${args.newInputs["length"]}`);
    assert.strictEqual(args.name, "res")
    assert.strictEqual(args.type, "testprovider:index:Random")
}

const beforeDeleteHook = new ResourceHook("beforeDelete", beforeDelete);

function beforeRefresh(args: ResourceHookArgs) {
    log.info(`beforeRefresh was called with length = ${args.oldInputs?.["length"]}`);
    if (args.name !== "res") {
        throw new Error(`beforeRefresh: expected name 'res', got '${args.name}'`);
    }
    if (args.type !== "testprovider:index:Random") {
        throw new Error(`beforeRefresh: expected type 'testprovider:index:Random', got '${args.type}'`);
    }
    if (args.oldInputs?.["length"] !== 10) {
        throw new Error(`beforeRefresh: expected oldInputs.length 10, got '${args.oldInputs?.["length"]}'`);
    }
    if (args.newInputs !== undefined || args.newOutputs !== undefined) {
        throw new Error("beforeRefresh: expected no new inputs or outputs");
    }
    fs.writeFileSync(path.join(markerDir, "beforeRefresh.txt"), "beforeRefresh was called");
}

function afterRefresh(args: ResourceHookArgs) {
    log.info(`afterRefresh was called with length = ${args.newInputs?.["length"]}`);
    if (args.name !== "res") {
        throw new Error(`afterRefresh: expected name 'res', got '${args.name}'`);
    }
    if (args.type !== "testprovider:index:Random") {
        throw new Error(`afterRefresh: expected type 'testprovider:index:Random', got '${args.type}'`);
    }
    if (args.oldInputs?.["length"] !== 10) {
        throw new Error(`afterRefresh: expected oldInputs.length 10, got '${args.oldInputs?.["length"]}'`);
    }
    if (args.newInputs?.["length"] !== 10) {
        throw new Error(`afterRefresh: expected newInputs.length 10, got '${args.newInputs?.["length"]}'`);
    }
    if (args.oldOutputs?.["result"] !== args.newOutputs?.["result"]) {
        throw new Error("afterRefresh: expected old and new outputs to have the same result");
    }
    fs.writeFileSync(path.join(markerDir, "afterRefresh.txt"), "afterRefresh was called");
}

const res = new Random("res", { length: 10 }, {
    hooks: {
        beforeCreate: [beforeCreateHook],
        beforeDelete: [beforeDeleteHook],
        // Refresh hooks are looked up from the running program, so anonymous hook functions are fine here.
        beforeRefresh: [beforeRefresh],
        afterRefresh: [afterRefresh],
    }
});

function funComp(args: ResourceHookArgs) {
    const childId = args.newOutputs["childId"]
    log.info(`funComp was called with child = ${childId}`);
    if (!childId) {
        throw new Error(`expected non empty childId, got '${childId}'`);
    }
    assert.strictEqual(args.name, "comp")
    assert.strictEqual(args.type, "testprovider:index:Component")
}

const hookComp = new ResourceHook("hook_fun_comp", funComp);

const comp = new Component("comp", { length: 7 }, {
    hooks: {
        afterCreate: [hookComp],
    }
});
