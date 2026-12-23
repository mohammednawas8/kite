plugins {
    application
}

dependencies {
    "implementation"(project(":runner"))
    "implementation"(project(":driver-agent-device"))
    "implementation"(project(":driver-fake"))
}

application {
    mainClass.set("dev.kite.cli.MainKt")
    applicationName = "kite"
}
