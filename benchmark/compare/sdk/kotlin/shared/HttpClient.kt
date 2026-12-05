import okhttp3.OkHttpClient
import okhttp3.Dispatcher
import java.io.File
import java.security.KeyStore
import java.security.cert.CertificateFactory
import javax.net.ssl.SSLContext
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509TrustManager

internal fun trustedClient(certificatePath: String, builder: OkHttpClient.Builder = OkHttpClient.Builder()): OkHttpClient {
    val certificate = File(certificatePath).inputStream().use {
        CertificateFactory.getInstance("X.509").generateCertificate(it)
    }
    val store = KeyStore.getInstance(KeyStore.getDefaultType()).apply {
        load(null, null); setCertificateEntry("fixture", certificate)
    }
    val factory = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm()).apply { init(store) }
    val manager = factory.trustManagers.filterIsInstance<X509TrustManager>().single()
    val tls = SSLContext.getInstance("TLS").apply { init(null, arrayOf(manager), null) }
    return builder.sslSocketFactory(tls.socketFactory, manager)
        // Match the SDK default; an injected client otherwise queues above five calls per host.
        .dispatcher(Dispatcher().apply {
            maxRequests = 16
            maxRequestsPerHost = 16
        })
        .callTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
        .connectTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
        .readTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
        .writeTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
        .retryOnConnectionFailure(false)
        .build()
}
