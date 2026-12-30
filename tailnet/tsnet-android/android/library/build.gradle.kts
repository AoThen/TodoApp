// Android library module — requires Android SDK to build (run in your env).
// 参考目录：未被 android/settings.gradle.kts include，不在构建图内，CI 从不编译。
// 目录内 Kotlin 仅作 Median fork 的参考实现（签名可能滞后于 gomobile 绑定，勿直接套用）。
plugins { id("com.android.library"); id("org.jetbrains.kotlin.android") }
android {
    namespace = "com.example.tsnetbridge"
    compileSdk = 34
    defaultConfig { minSdk = 26 }
}
dependencies {
    // Reference only. Median injects the gomobile AAR directly.
    implementation(files("../../out/tsnetbridge-release.aar"))
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("androidx.webkit:webkit:1.11.0")
}
