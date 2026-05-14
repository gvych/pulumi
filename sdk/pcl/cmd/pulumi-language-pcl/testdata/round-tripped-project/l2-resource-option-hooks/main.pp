config hookTestFile "string" {}
config hookPreviewFile "string" {}
config hookRefreshFile "string" {}

hook "createHook" {
    command = ["touch", hookTestFile]
}

hook "previewHook" {
    command = ["touch", "${hookPreviewFile}_${args.name}"]
    onDryRun = true
}

hook "refreshHook" {
    command = ["touch", hookRefreshFile]
}

resource "res" "simple:index:Resource" {
    value = true
    options {
        hooks = {
            beforeCreate = [createHook, previewHook]
            afterRefresh = [refreshHook]
        }
    }
}
