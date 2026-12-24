package tap

import (
	"container/list"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type CA struct {
	Path    string
	root    *x509.Certificate
	key     *ecdsa.PrivateKey
	mu      sync.Mutex
	cache   map[string]*list.Element
	order   *list.List
	signing singleflight.Group
}

type leaf struct {
	host string
	cert *tls.Certificate
}

func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tap-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func serial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil
}

func OpenCA(dir string) (*CA, error) {
	identity := filepath.Join(dir, "ca-identity.pem")
	path := filepath.Join(dir, "ca-cert.pem")
	data, err := os.ReadFile(identity)
	if os.IsNotExist(err) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		n, err := serial()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		root := &x509.Certificate{SerialNumber: n, Subject: pkix.Name{CommonName: "Verge Tap Local CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
		certDER, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
		if err != nil {
			return nil, err
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		data = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...)
		if err = atomicWrite(identity, data); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := os.Chmod(identity, 0600); err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || !pair.Leaf.IsCA || time.Until(pair.Leaf.NotAfter) < 24*time.Hour {
		return nil, fmt.Errorf("invalid or expired CA identity at %s", identity)
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	if err := atomicWrite(path, public); err != nil {
		return nil, err
	}
	return &CA{Path: path, root: pair.Leaf, key: key, cache: make(map[string]*list.Element), order: list.New()}, nil
}

func (ca *CA) cached(host string) *tls.Certificate {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if e := ca.cache[host]; e != nil {
		ca.order.MoveToFront(e)
		cert := e.Value.(leaf).cert
		if time.Until(cert.Leaf.NotAfter) > time.Hour {
			return cert
		}
		ca.order.Remove(e)
		delete(ca.cache, host)
	}
	return nil
}

func (ca *CA) certificate(host string) (*tls.Certificate, error) {
	if cert := ca.cached(host); cert != nil {
		return cert, nil
	}
	value, err, _ := ca.signing.Do(host, func() (any, error) {
		if cert := ca.cached(host); cert != nil {
			return cert, nil
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		n, err := serial()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		template := &x509.Certificate{SerialNumber: n, Subject: pkix.Name{CommonName: host}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(0, 0, 7), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		if ca.root.NotAfter.Before(template.NotAfter) {
			template.NotAfter = ca.root.NotAfter
		}
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = []net.IP{ip}
		} else {
			template.DNSNames = []string{host}
		}
		der, err := x509.CreateCertificate(rand.Reader, template, ca.root, &key.PublicKey, ca.key)
		if err != nil {
			return nil, err
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}
		ca.mu.Lock()
		defer ca.mu.Unlock()
		ca.cache[host] = ca.order.PushFront(leaf{host, cert})
		if ca.order.Len() > 256 {
			e := ca.order.Back()
			delete(ca.cache, e.Value.(leaf).host)
			ca.order.Remove(e)
		}
		return cert, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*tls.Certificate), nil
}
