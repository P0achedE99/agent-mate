// 仓库顺序：先阿里云镜像（国内加速），找不到再回退官方源。
// CI 运行器在海外，从那边访问镜像站不稳定（Gradle 对连接错误是直接判失败，不会换下一个
// 仓库重试），所以设置了环境变量 CI 时不挂镜像、直连官方源；本机想临时走官方源：
// 加 -Pagentmate.mavenMirror=false
// （settings 脚本的 pluginManagement 块在预编译阶段执行，引用不到脚本里定义的顶层函数，
//   所以两个块各算一遍）

pluginManagement {
    repositories {
        val useMirror = providers.gradleProperty("agentmate.mavenMirror")
            .map(String::toBoolean)
            .getOrElse(!providers.environmentVariable("CI").isPresent)
        if (useMirror) {
            maven("https://maven.aliyun.com/repository/google")
            maven("https://maven.aliyun.com/repository/public")
            maven("https://maven.aliyun.com/repository/gradle-plugin")
        }
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        val useMirror = providers.gradleProperty("agentmate.mavenMirror")
            .map(String::toBoolean)
            .getOrElse(!providers.environmentVariable("CI").isPresent)
        if (useMirror) {
            maven("https://maven.aliyun.com/repository/google")
            maven("https://maven.aliyun.com/repository/public")
        }
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
    }
}

rootProject.name = "agentmate"
include(":app")
