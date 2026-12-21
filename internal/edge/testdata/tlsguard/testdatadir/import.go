package version

// go skips testdata directories in patterns and walks, but an explicit
// import compiles the package into every build (Astra branch R1 P2 #3).
import _ "github.com/carlosframework/platform/internal/version/testdata/tlsguardtd"
