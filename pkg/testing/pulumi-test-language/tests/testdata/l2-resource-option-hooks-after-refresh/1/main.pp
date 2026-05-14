config hookMarkerFile "string" {}

hook "afterRefHook" {
    command = ["touch", hookMarkerFile]
}

resource "res" "simple:index:Resource" {
    value = true
    options {
        hooks = {
            afterRefresh = [afterRefHook]
        }
    }
}
