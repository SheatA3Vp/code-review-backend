package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

type ONNXModel struct {
	session *ort.DynamicAdvancedSession
	version string
	mu      sync.RWMutex
}

var onnxEnvironment struct {
	sync.Mutex
	users int
	path  string
}

var outputNames = []string{"ai_probability", "conditional_ai_ratio", "estimated_ai_ratio"}

func OpenONNXModel(path, libraryPath string) (*ONNXModel, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	if libraryPath == "" {
		switch runtime.GOOS {
		case "windows":
			libraryPath = "onnxruntime.dll"
		case "darwin":
			libraryPath = "libonnxruntime.dylib"
		default:
			libraryPath = "libonnxruntime.so"
		}
	}
	if err := acquireONNX(libraryPath); err != nil {
		return nil, err
	}
	model, err := loadONNXModel(path)
	if err != nil {
		return nil, errors.Join(err, releaseONNX())
	}
	return model, nil
}

func acquireONNX(path string) error {
	onnxEnvironment.Lock()
	defer onnxEnvironment.Unlock()
	if onnxEnvironment.users == 0 {
		ort.SetSharedLibraryPath(path)
		if err := ort.InitializeEnvironment(); err != nil {
			return fmt.Errorf("initialize ONNX Runtime: %w", err)
		}
		onnxEnvironment.path = path
	} else if path != onnxEnvironment.path {
		return errors.New("another ONNX Runtime library is already loaded")
	}
	onnxEnvironment.users++
	return nil
}

func releaseONNX() error {
	onnxEnvironment.Lock()
	defer onnxEnvironment.Unlock()
	onnxEnvironment.users--
	if onnxEnvironment.users == 0 {
		return ort.DestroyEnvironment()
	}
	return nil
}

func loadONNXModel(path string) (*ONNXModel, error) {
	options, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer options.Destroy()
	if err := options.SetIntraOpNumThreads(1); err != nil {
		return nil, err
	}
	if err := options.SetInterOpNumThreads(1); err != nil {
		return nil, err
	}
	session, err := ort.NewDynamicAdvancedSession(path, []string{"features"}, outputNames, options)
	if err != nil {
		return nil, err
	}
	version, err := validateModelSchema(session)
	if err != nil {
		return nil, errors.Join(err, session.Destroy())
	}
	return &ONNXModel{session: session, version: version}, nil
}

func validateModelSchema(session *ort.DynamicAdvancedSession) (string, error) {
	meta, err := session.GetModelMetadata()
	if err != nil {
		return "", err
	}
	defer meta.Destroy()

	schema, _, err := meta.LookupCustomMetadataMap("feature_schema_version")
	if err != nil {
		return "", err
	}
	hash, _, err := meta.LookupCustomMetadataMap("feature_schema_hash")
	if err != nil {
		return "", err
	}
	names, _, err := meta.LookupCustomMetadataMap("feature_names")
	if err != nil {
		return "", err
	}
	var columns []string
	expected := sha256.Sum256([]byte(featureSchemaVersion + "\n" + strings.Join(featureNames[:], "\n")))
	if schema != featureSchemaVersion || hash != hex.EncodeToString(expected[:]) ||
		json.Unmarshal([]byte(names), &columns) != nil || !slices.Equal(columns, featureNames[:]) {
		return "", errors.New("ONNX feature schema does not match the Go extractor")
	}
	version, _, err := meta.LookupCustomMetadataMap("model_version")
	return version, err
}

func (m *ONNXModel) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil {
		return nil
	}
	err := m.session.Destroy()
	m.session = nil
	return errors.Join(err, releaseONNX())
}

func (m *ONNXModel) predict(features [len(featureNames)]float64) (AIAnalysis, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.session == nil {
		return AIAnalysis{}, errors.New("ONNX model is closed")
	}

	input, err := ort.NewTensor(ort.NewShape(1, int64(len(features))), features[:])
	if err != nil {
		return AIAnalysis{}, err
	}
	defer input.Destroy()
	outputs := make([]ort.Value, len(outputNames))
	defer func() {
		for _, output := range outputs {
			if output != nil {
				_ = output.Destroy()
			}
		}
	}()
	if err := m.session.Run([]ort.Value{input}, outputs); err != nil {
		return AIAnalysis{}, err
	}
	var probabilities [3]float64
	for i, output := range outputs {
		value, ok := output.(*ort.Tensor[float64])
		if !ok || len(value.GetData()) != 1 {
			return AIAnalysis{}, fmt.Errorf("invalid ONNX output %s", outputNames[i])
		}
		p := value.GetData()[0]
		if math.IsNaN(p) || p < 0 || p > 1 {
			return AIAnalysis{}, fmt.Errorf("ONNX output %s is outside [0, 1]", outputNames[i])
		}
		probabilities[i] = p
	}
	report := AIAnalysis{
		Status:             "available",
		AIProbability:      &probabilities[0],
		ConditionalAIRatio: &probabilities[1],
		EstimatedAIRatio:   &probabilities[2],
	}
	if m.version != "" {
		report.ModelVersion = &m.version
	}
	return report, nil
}
