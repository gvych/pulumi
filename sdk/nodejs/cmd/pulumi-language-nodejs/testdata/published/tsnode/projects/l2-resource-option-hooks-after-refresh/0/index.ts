import * as pulumi from "@pulumi/pulumi";
import * as child_process from "child_process";
import * as simple from "@pulumi/simple";

const config = new pulumi.Config();
const hookMarkerFile = config.require("hookMarkerFile");
const afterRefHook = new pulumi.ResourceHook("afterRefHook", (args) => {
    child_process.execFileSync("touch", [hookMarkerFile]);
});
const res = new simple.Resource("res", {value: true}, {
    hooks: {
        afterRefresh: [afterRefHook],
    },
});
