import pulumi
import pulumi_simple as simple
import subprocess

config = pulumi.Config()
hook_marker_file = config.require("hookMarkerFile")
def _after_ref_hook(args):
    subprocess.run(["touch", hook_marker_file])
after_ref_hook = pulumi.ResourceHook("afterRefHook", _after_ref_hook)
res = simple.Resource("res", value=True,
opts = pulumi.ResourceOptions(hooks=pulumi.ResourceHookBinding(after_refresh=[after_ref_hook])))
