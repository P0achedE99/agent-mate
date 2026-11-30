import java.util.Properties

plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
    alias(libs.plugins.ksp)
    alias(libs.plugins.hilt)
}

android {
    namespace = "com.poachedegg.agentmate"
    compileSdk = 36

    // 正式签名只从本机不进版本库的 keystore.properties 读取（格式见仓库外备份
    // C:/Users/<用户>/.agentmate/agentmate-release.properties）。文件不存在时不接签名，
    // release 仍可出未签名包，只在出包任务末尾提醒，不在此处刷配置期日志。
    val keystorePropsFile = rootProject.file("keystore.properties")
    val keystoreProps = Properties().apply {
        if (keystorePropsFile.exists()) keystorePropsFile.inputStream().use { load(it) }
    }

    defaultConfig {
        applicationId = "com.poachedegg.agentmate"
        minSdk = 26
        targetSdk = 36
        versionCode = 1
        versionName = "0.1.0"
    }

    signingConfigs {
        if (keystorePropsFile.exists()) {
            create("release") {
                storeFile = file(keystoreProps.getProperty("storeFile"))
                storePassword = keystoreProps.getProperty("storePassword")
                keyAlias = keystoreProps.getProperty("keyAlias")
                keyPassword = keystoreProps.getProperty("keyPassword")
            }
        }
    }

    buildTypes {
        debug {
            isMinifyEnabled = false
            // 调试包连的后端地址：模拟器默认走 10.0.2.2 访问宿主机；真机用 -PdevHost=127.0.0.1，
            // 配合 `adb reverse tcp:18090 tcp:18090`（把手机上的回环端口转发到电脑），不必和电脑同一网络
            val devHost = providers.gradleProperty("devHost").orNull ?: "10.0.2.2"
            buildConfigField("String", "API_BASE_URL", "\"http://$devHost:18090/api/v1/\"")
        }
        release {
            // 正式包开 R8 压缩与资源收缩；接口与网页同源在正式域名（对象存储另在 oss.agent-mate.top）
            isMinifyEnabled = true
            isShrinkResources = true
            buildConfigField("String", "API_BASE_URL", "\"https://ai.agent-mate.top/api/v1/\"")
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
            if (keystorePropsFile.exists()) {
                signingConfig = signingConfigs.getByName("release")
            }
        }
        create("releaseSmoke") {
            // 与 release 相同的 R8 与资源收缩配置，用于在模拟器上冒烟混淆后的包：
            // 包名带 .smoke 后缀可与正式包并存，签名用 debug 密钥方便安装，
            // 后端指向开发机（模拟器 10.0.2.2），与 debug 一致
            initWith(getByName("release"))
            matchingFallbacks += listOf("release")
            applicationIdSuffix = ".smoke"
            versionNameSuffix = "-smoke"
            buildConfigField("String", "API_BASE_URL", "\"http://10.0.2.2:18090/api/v1/\"")
            signingConfig = signingConfigs.getByName("debug")
        }
    }

    tasks.matching { it.name == "assembleRelease" }.configureEach {
        doLast {
            if (!keystorePropsFile.exists()) {
                logger.warn(
                    "警告：未找到 mobile/android/keystore.properties，本次 release APK 未签名。" +
                        "签名接法与口令文件格式见仓库外备份（密钥库同目录 agentmate-release.properties）。"
                )
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    packaging {
        resources {
            // 去掉依赖里带的重复说明文件
            excludes += "/META-INF/{AL2.0,LGPL2.1}"
        }
    }

    testOptions {
        unitTests {
            // 单测里允许使用 android.util.Log 等仅返回默认值
            isReturnDefaultValues = true
        }
    }
}

// Kotlin 字节码目标显式钉在 17，与上面的 compileOptions 一致。不写的话 Kotlin 跟着
// 「运行 Gradle 的那个 JDK」走，CI 用 JDK 21 跑就会和 Java 目标 17 对不上而直接报错
kotlin {
    compilerOptions {
        jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
    }
}

dependencies {
    // Compose：版本统一由 BOM 管理
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.compose.ui.graphics)
    implementation(libs.compose.ui.tooling.preview)
    implementation(libs.compose.material3)
    // 大屏（平板 / 折叠屏）窗口尺寸分级：官方 WindowSizeClass，版本随 Compose BOM
    implementation(libs.compose.material3.window.sizeclasses)
    implementation(libs.compose.material.icons.extended)
    debugImplementation(libs.compose.ui.tooling)

    // AndroidX 基础
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.splashscreen)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.lifecycle.runtime.ktx)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.androidx.navigation.compose)

    // Hilt（KSP）
    implementation(libs.hilt.android)
    ksp(libs.hilt.compiler)
    implementation(libs.androidx.hilt.navigation.compose)
    implementation(libs.androidx.hilt.work)
    ksp(libs.androidx.hilt.compiler)

    // 偏好与加密存储
    implementation(libs.datastore.preferences)
    implementation(libs.security.crypto)
    implementation(libs.androidx.exifinterface)

    // 本地离线缓存库（会话与消息写穿缓存）：编译器走既有 KSP，不另引入 kapt
    implementation(libs.room.runtime)
    implementation(libs.room.ktx)
    ksp(libs.room.compiler)

    // 后台任务、媒体、小组件（本阶段仅接依赖）
    implementation(libs.work.runtime.ktx)
    implementation(libs.media3.exoplayer)
    implementation(libs.media3.ui)
    implementation(libs.glance.appwidget)
    implementation(libs.glance.material3)

    // 图片加载
    implementation(libs.coil.compose)

    // 公式渲染与 Mermaid 同策略：WebView + assets 内置脚本（KaTeX，MIT），无新依赖

    // 网络层
    implementation(libs.retrofit)
    implementation(libs.retrofit.kotlinx.serialization)
    implementation(libs.okhttp)
    implementation(libs.okhttp.logging)
    implementation(libs.okhttp.sse)
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.kotlinx.coroutines.android)

    // JVM 单元测试
    testImplementation(libs.junit)
    testImplementation(libs.kotlinx.coroutines.test)
    testImplementation(libs.okhttp.mockwebserver)
}
