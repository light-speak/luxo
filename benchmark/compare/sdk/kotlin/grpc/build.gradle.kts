import com.google.protobuf.gradle.*

plugins {
    kotlin("jvm") version "2.4.20"
    id("com.google.protobuf") version "0.10.0"
    application
}
repositories { mavenCentral() }
layout.buildDirectory.set(file("../../../../../.tmp/grpc-kotlin-build"))
kotlin { compilerOptions {
    allWarningsAsErrors.set(true)
    jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.fromTarget("26"))
} }
dependencyLocking { lockAllConfigurations() }

dependencies {
    implementation("io.grpc:grpc-netty-shaded:1.85.1")
    implementation("io.grpc:grpc-protobuf:1.85.1")
    implementation("io.grpc:grpc-stub:1.85.1")
    implementation("io.grpc:grpc-kotlin-stub:1.5.0")
    implementation("com.google.protobuf:protobuf-java:4.36.2")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.9.0")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.7.0")
    compileOnly("javax.annotation:javax.annotation-api:1.3.2")
    testImplementation("com.squareup.okhttp3:okhttp:4.12.0")
    testImplementation("org.junit.jupiter:junit-jupiter:5.10.2")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher:1.10.2")
}
sourceSets.main { proto { srcDir("../../../fixture") } }
protobuf {
    protoc { artifact = "com.google.protobuf:protoc:4.36.2" }
    plugins {
        create("grpc") { artifact = "io.grpc:protoc-gen-grpc-java:1.85.1" }
        create("grpckt") { artifact = "io.grpc:protoc-gen-grpc-kotlin:1.5.0:jdk8@jar" }
    }
    generateProtoTasks { all().forEach { task ->
        task.plugins { create("grpc"); create("grpckt") }
    } }
}
application {
    mainClass.set("EchoKt")
    applicationDefaultJvmArgs = listOf("--enable-native-access=ALL-UNNAMED")
}
tasks.test {
    useJUnitPlatform()
    jvmArgs("--enable-native-access=ALL-UNNAMED")
    environment("TEST_TLS_DIR", providers.environmentVariable("TEST_TLS_DIR").orElse("").get())
}

kotlin.sourceSets.named("main") {
    kotlin.srcDir("../shared")
    kotlin.exclude("HttpClient.kt")
}
kotlin.sourceSets.named("test") {
    kotlin.srcDir("../shared")
    kotlin.exclude("MeasurementPhase.kt")
}
