package main

import (
	"os/exec"

	"example.com/pulumi-simple/sdk/go/v2/simple"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		cfg := config.New(ctx, "")
		hookMarkerFile := cfg.Require("hookMarkerFile")
		afterRefHook, err := ctx.RegisterResourceHook("afterRefHook", func(args *pulumi.ResourceHookArgs) error {
			return exec.Command("touch", hookMarkerFile).Run()
		}, nil)
		if err != nil {
			return err
		}
		_, err = simple.NewResource(ctx, "res", &simple.ResourceArgs{
			Value: pulumi.Bool(true),
		}, pulumi.ResourceHooks(&pulumi.ResourceHookBinding{AfterRefresh: []*pulumi.ResourceHook{afterRefHook}}))
		if err != nil {
			return err
		}
		return nil
	})
}
