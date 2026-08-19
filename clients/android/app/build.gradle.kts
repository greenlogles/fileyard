plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
}

android {
    namespace = "xyz.lagoland.dormer"
    compileSdk = 35

    defaultConfig {
        applicationId = "xyz.lagoland.dormer"
        // Scoped storage is mandatory from 29, so there is one storage model to
        // write against instead of two. Older devices lose the app, not data.
        minSdk = 29
        targetSdk = 35
        versionCode = 1
        // Overridden by CI with -PversionName=<derived version>, so a build on
        // a device can be identified. Without it every APK reports the same
        // string and there is no way to tell which one is installed.
        versionName = (project.findProperty("versionName") as String?) ?: "0.1.0-dev"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    buildTypes {
        release {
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
