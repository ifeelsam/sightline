plugins {
    alias(libs.plugins.android.application)
}

// The browser UI lives in the hub; the app ships the same files (for standalone mode).
abstract class CopyWebUi : DefaultTask() {
    @get:InputDirectory abstract val from: DirectoryProperty
    @get:OutputDirectory abstract val into: DirectoryProperty
    @get:Inject abstract val fs: FileSystemOperations

    @TaskAction fun copy() {
        fs.sync {
            from(this@CopyWebUi.from)
            into(this@CopyWebUi.into.dir("ui"))
        }
    }
}
val copyWebUi = tasks.register<CopyWebUi>("copyWebUi") {
    from = rootProject.layout.projectDirectory.dir("../server/internal/web/ui")
}
androidComponents.onVariants { it.sources.assets?.addGeneratedSourceDirectory(copyWebUi, CopyWebUi::into) }

val keystore = System.getenv("ANDROID_KEYSTORE_FILE")?.takeIf { it.isNotEmpty() }

android {
    namespace = "dev.ifeelsam.sightline"
    compileSdk = 37

    defaultConfig {
        applicationId = "dev.ifeelsam.sightline"
        minSdk = 29
        targetSdk = 37
        versionCode = System.getenv("GITHUB_RUN_NUMBER")?.toInt() ?: 1
        versionName = "0.4.0"
    }
    signingConfigs {
        if (keystore != null) create("release") {
            storeFile = file(keystore)
            storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
            keyAlias = System.getenv("ANDROID_KEY_ALIAS")
            keyPassword = System.getenv("ANDROID_KEY_PASSWORD")
        }
    }
    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
            // Without the secrets (forks, first setup) the APK still builds, with a throwaway key.
            signingConfig = signingConfigs.getByName(if (keystore != null) "release" else "debug")
        }
    }
    buildFeatures.buildConfig = true
}

kotlin.jvmToolchain(21)

dependencies {
    testImplementation(libs.junit)
    testImplementation(libs.json)
}
