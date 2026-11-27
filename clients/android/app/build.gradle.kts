plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
}

android {
    namespace = "app.fileyard"
    compileSdk = 36

    defaultConfig {
        applicationId = "app.fileyard"
        // Scoped storage is mandatory from 29, so there is one storage model to
        // write against instead of two. Older devices lose the app, not data.
        minSdk = 29
        targetSdk = 36
        // CI passes the commit count; Play rejects a versionCode it has seen.
        versionCode = (project.findProperty("versionCode") as String?)?.toInt() ?: 3
        // Overridden by CI with -PversionName=<derived version>, so a build on
        // a device can be identified. Without it every APK reports the same
        // string and there is no way to tell which one is installed.
        versionName = (project.findProperty("versionName") as String?) ?: "0.1.0-dev"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    // Upload key for Play. Read from ~/.gradle/gradle.properties or -P flags, so
    // neither the keystore nor its passwords are in the repository. Absent, the
    // release build is simply unsigned.
    val uploadStore = project.findProperty("fileyardUploadStore") as String?
    if (uploadStore != null) {
        signingConfigs.create("upload") {
            storeFile = file(uploadStore)
            storePassword = project.findProperty("fileyardUploadStorePassword") as String?
            keyAlias = "upload"
            keyPassword = project.findProperty("fileyardUploadStorePassword") as String?
        }
    }

    buildTypes {
        release {
            signingConfigs.findByName("upload")?.let { signingConfig = it }
            isMinifyEnabled = false
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
    buildFeatures {
        compose = true
        // For BuildConfig.VERSION_NAME, shown on the home screen.
        buildConfig = true
    }
    sourceSets {
        getByName("main").java.srcDirs("src/main/kotlin")
        getByName("test").java.srcDirs("src/test/kotlin")
    }
}

// The note editor is the web UI's own (web/src/notes), built into the APK's
// assets rather than committed: a second checked-in copy of a build output is
// exactly what drifts. Needs Node and npm wherever the APK is built.
val noteEditorAssets = layout.buildDirectory.dir("generated/noteEditor")
val buildNoteEditor = tasks.register<Exec>("buildNoteEditor") {
    val web = rootProject.file("../../web")
    val out = noteEditorAssets.get().dir("notes").asFile
    workingDir = web
    inputs.dir(web.resolve("src"))
    inputs.files(web.resolve("package.json"), web.resolve("package-lock.json"),
        web.resolve("notes-android.html"), web.resolve("vite.android.config.ts"))
    outputs.dir(noteEditorAssets)
    commandLine("sh", "-c", "[ -d node_modules ] || npm ci; npm run build:android -- --outDir \"$1\"", "sh", out.absolutePath)
}
android.sourceSets.getByName("main").assets.srcDir(noteEditorAssets)
tasks.named("preBuild") { dependsOn(buildNoteEditor) }

dependencies {
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.lifecycle.runtime.ktx)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.activity.compose)
    implementation(platform(libs.androidx.compose.bom))
    implementation(libs.androidx.ui)
    implementation(libs.androidx.ui.graphics)
    implementation(libs.androidx.ui.tooling.preview)
    implementation(libs.androidx.material3)
    implementation(libs.androidx.material.icons.extended)
    implementation(libs.androidx.work.runtime.ktx)
    implementation(libs.okhttp)

    testImplementation(libs.junit)
    // org.json ships in the platform, so the app does not bundle it -- but the
    // android.jar on the unit-test classpath is stubs that throw. This is the
    // real implementation, for tests only.
    testImplementation(libs.json)
}
