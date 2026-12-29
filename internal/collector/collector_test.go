package collector

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
	"github.com/project-koku/koku-metrics-operator/internal/testutils"
)

const epsilon = 0.00001

func nearlyEqual(a, b float64) bool {
	absA := math.Abs(a)
	absB := math.Abs(b)
	diff := math.Abs(a - b)

	if a == b || (math.IsNaN(a) && math.IsNaN(b)) { // shortcut, handles infinities
		return true
	} else if a == 0 || b == 0 || (absA+absB < math.SmallestNonzeroFloat64) {
		// a or b is zero or both are extremely close to it
		// relative error is less meaningful here
		return diff < (epsilon * math.MaxFloat64)
	} else { // use relative error
		return diff/math.Min((absA+absB), math.MaxFloat64) < epsilon
	}
}

// Unmarshal is a function that unmarshals the data from the
// reader into the specified value.
var Unmarshal = func(r io.Reader, v interface{}) error {
	return json.NewDecoder(r).Decode(v)
}

// Load loads the file at path into v.
func Load(path string, v interface{}, t *testing.T) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Failed to open file: %v", err)
	}
	defer f.Close()
	if err := Unmarshal(f, v); err != nil {
		t.Fatalf("Failed to unmarshal: %v", err)
	}
}

var (
	fakeCR = &metricscfgv1beta1.MetricsConfig{Spec: metricscfgv1beta1.MetricsConfigSpec{
		PrometheusConfig: metricscfgv1beta1.PrometheusSpec{
			DisableMetricsCollectionCostManagement:       &falseDef,
			DisableMetricsCollectionResourceOptimization: &falseDef,
		},
	}}
	fakeDirCfg = &dirconfig.DirectoryConfig{
		Parent:  dirconfig.Directory{Path: "."},
		Reports: dirconfig.Directory{Path: "./test_files/test_reports"},
	}
	localTime, _  = time.Parse(time.RFC3339, "2020-11-06T19:43:23Z")
	t             = localTime.UTC()
	fakeTimeRange = promv1.Range{
		Start: time.Date(t.Year(), t.Month(), t.Day(), t.Hour()-1, 0, 0, 0, t.Location()),
		End:   time.Date(t.Year(), t.Month(), t.Day(), t.Hour()-1, 59, 59, 0, t.Location()),
		Step:  time.Minute,
	}
)

func getFiles(dir string, t *testing.T) map[string]*os.File {
	fileMap := make(map[string]*os.File)
	filelist, err := os.ReadDir(filepath.Join("test_files", dir))
	if err != nil {
		t.Fatalf("Failed to read %s directory", dir)
	}
	for _, file := range filelist {
		f, err := os.Open(filepath.Join("test_files", dir, file.Name()))
		if err != nil {
			t.Fatalf("failed to open %s: %v", file.Name(), err)
		}
		t.Cleanup(func() { f.Close() })
		fileMap[file.Name()] = f
	}
	return fileMap
}

func sortedRecords(file *os.File) ([][]string, error) {
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file.Name(), err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("missing CSV header in %s", file.Name())
	}
	// Map iteration can reorder resources. Keep duplicate records visible.
	slices.SortFunc(rows[1:], slices.Compare[[]string])
	return rows, nil
}

func compareFiles(expected, generated *os.File) error {
	want, err := sortedRecords(expected)
	if err != nil {
		return err
	}
	got, err := sortedRecords(generated)
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return fmt.Errorf("got %d records, want %d", len(got), len(want))
	}
	for i, row := range got {
		if !slices.Equal(row, want[i]) {
			return fmt.Errorf("record %d: got %q, want %q", i, row, want[i])
		}
	}
	return nil
}

func TestMain(m *testing.M) {
	logf.SetLogger(testutils.ZapLogger(true))
	code := m.Run()
	os.Exit(code)
}

func newFixtureCollector(t *testing.T) *PrometheusCollector {
	t.Helper()
	mapResults := make(mappedMockPromResult)
	queryList := []*querys{nodeQueries, namespaceQueries, podQueries, volQueries, vmQueries, costNvidiaGpuMemoryCapacityMIGQueries, costNvidiaGpuMemoryCapacityNonMIGQueries, costNvidiaGpuUtilizationQueries, costNvidiaGpuMaxSlicesQueries}
	for _, q := range queryList {
		for _, query := range *q {
			res := &model.Matrix{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}
	}

	qs := append(*rosContainerQueries, rosNamespaceFilter)
	for _, query := range qs {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	// Add ros namespace queries
	for _, query := range *rosNamespaceQueries {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	copyfakeTimeRange := fakeTimeRange
	return &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
}

func TestGenerateReports(t *testing.T) {
	fakeCollector := newFixtureCollector(t)
	for range 2 {
		if err := GenerateReports(fakeCR, fakeDirCfg, fakeCollector); err != nil {
			t.Fatalf("Failed to generate reports: %v", err)
		}
	}

	// ####### everything below compares the generated reports to the expected reports #######
	expectedMap := getFiles("expected_reports", t)
	generatedMap := getFiles("test_reports", t)

	if len(expectedMap) != len(generatedMap) {
		t.Errorf("incorrect number of reports generated")
	}

	for expected, expectedinfo := range expectedMap {
		generatedinfo, ok := generatedMap[expected]
		if !ok {
			t.Errorf("%s report file was not generated", expected)
		} else {
			if err := compareFiles(expectedinfo, generatedinfo); err != nil {
				t.Errorf("%s files do not compare: error: %v", expected, err)
			}
		}
	}

	if err := fakeDirCfg.Reports.RemoveContents(); err != nil {
		t.Fatal("failed to cleanup reports directory")
	}
}

func TestGenerateReportsNoROS(t *testing.T) {
	mapResults := make(mappedMockPromResult)
	queryList := []*querys{nodeQueries, namespaceQueries, podQueries, volQueries, vmQueries, costNvidiaGpuMemoryCapacityMIGQueries, costNvidiaGpuMemoryCapacityNonMIGQueries, costNvidiaGpuUtilizationQueries, costNvidiaGpuMaxSlicesQueries}
	for _, q := range queryList {
		for _, query := range *q {
			res := &model.Matrix{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}
	}

	qs := append(*rosContainerQueries, rosNamespaceFilter)
	for _, query := range qs {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	// Add ros namespace queries
	for _, query := range *rosNamespaceQueries {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	noRosCR := fakeCR.DeepCopy()
	noRosCR.Spec.PrometheusConfig.DisableMetricsCollectionResourceOptimization = &trueDef
	if err := GenerateReports(noRosCR, fakeDirCfg, fakeCollector); err != nil {
		t.Errorf("Failed to generate reports: %v", err)
	}

	// ####### everything below compares the generated reports to the expected reports #######
	expectedMap := getFiles("expected_reports", t)
	generatedMap := getFiles("test_reports", t)
	expectedDiff := 2 // The expected diff is equal to the number of ROS reports we generate. If we add or remove reports, this number should change

	if len(expectedMap)-len(generatedMap) != expectedDiff {
		t.Errorf("incorrect number of reports generated")
	}
	if err := fakeDirCfg.Reports.RemoveContents(); err != nil {
		t.Fatal("failed to cleanup reports directory")
	}
}

func TestGenerateReportsNoEnabledROS(t *testing.T) {
	mapResults := make(mappedMockPromResult)
	queryList := []*querys{nodeQueries, namespaceQueries, podQueries, volQueries, vmQueries, costNvidiaGpuMemoryCapacityMIGQueries, costNvidiaGpuMemoryCapacityNonMIGQueries, costNvidiaGpuUtilizationQueries, costNvidiaGpuMaxSlicesQueries}
	for _, q := range queryList {
		for _, query := range *q {
			res := &model.Matrix{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}
	}

	// add the namespace specific query
	res := &model.Vector{}
	mapResults[rosNamespaceFilter.QueryString] = &mockPromResult{value: *res}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	var err error
	if err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector); err == nil {
		t.Errorf("Something failed: %v", err)
	}
	if !errors.Is(err, ErrROSNoEnabledNamespaces) {
		t.Errorf("incorrect error returned: %v", err)
	}

	// ####### everything below compares the generated reports to the expected reports #######
	expectedMap := getFiles("expected_reports", t)
	generatedMap := getFiles("test_reports", t)
	expectedDiff := 2 // The expected diff is equal to the number of ROS reports we generate. If we add or remove reports, this number should change

	if len(expectedMap)-len(generatedMap) != expectedDiff {
		t.Errorf("incorrect number of reports generated")
	}
	if err := fakeDirCfg.Reports.RemoveContents(); err != nil {
		t.Fatal("failed to cleanup reports directory")
	}
}

func TestGenerateReportsNoCost(t *testing.T) {
	mapResults := make(mappedMockPromResult)
	queryList := []*querys{nodeQueries, namespaceQueries, podQueries, volQueries, vmQueries, costNvidiaGpuMemoryCapacityMIGQueries, costNvidiaGpuMemoryCapacityNonMIGQueries, costNvidiaGpuUtilizationQueries, costNvidiaGpuMaxSlicesQueries}
	for _, q := range queryList {
		for _, query := range *q {
			res := &model.Matrix{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}
	}

	qs := append(*rosContainerQueries, rosNamespaceFilter)
	for _, query := range qs {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	// Add ros namespace queries
	for _, query := range *rosNamespaceQueries {
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", query.Name), res, t)
		mapResults[query.QueryString] = &mockPromResult{value: *res}
	}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	noCostCR := fakeCR.DeepCopy()
	noCostCR.Spec.PrometheusConfig.DisableMetricsCollectionCostManagement = &trueDef
	if err := GenerateReports(noCostCR, fakeDirCfg, fakeCollector); err != nil {
		t.Errorf("Failed to generate reports: %v", err)
	}

	// ####### everything below compares the generated reports to the expected reports #######
	expectedMap := getFiles("expected_reports", t)
	generatedMap := getFiles("test_reports", t)
	expectedDiff := 6 // The expected diff is equal to the number of Cost reports we generate. If we add or remove reports, this number should change

	if len(expectedMap)-len(generatedMap) != expectedDiff {
		t.Errorf("incorrect number of reports generated")
	}
	if err := fakeDirCfg.Reports.RemoveContents(); err != nil {
		t.Fatal("failed to cleanup reports directory")
	}
}

func TestGenerateReportsQueryErrors(t *testing.T) {
	MaxRetries = 1

	// Helper function to set up fresh test data
	setupTestData := func() mappedMockPromResult {
		mapResults := make(mappedMockPromResult)
		queryList := []*querys{nodeQueries, podQueries, volQueries, namespaceQueries, vmQueries, costNvidiaGpuMemoryCapacityMIGQueries, costNvidiaGpuMemoryCapacityNonMIGQueries, costNvidiaGpuUtilizationQueries, costNvidiaGpuMaxSlicesQueries}
		for _, q := range queryList {
			for _, query := range *q {
				res := &model.Matrix{}
				Load(filepath.Join("test_files", "test_data", query.Name), res, t)
				mapResults[query.QueryString] = &mockPromResult{value: *res}
			}
		}

		// add the namespace specific query
		res := &model.Vector{}
		Load(filepath.Join("test_files", "test_data", rosNamespaceFilter.Name), res, t)
		mapResults[rosNamespaceFilter.QueryString] = &mockPromResult{value: *res}

		// Add ros namespace queries
		for _, query := range *rosNamespaceQueries {
			res := &model.Vector{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}

		// Add ros container queries
		qs := append(*rosContainerQueries, rosNamespaceFilter)
		for _, query := range qs {
			res := &model.Vector{}
			Load(filepath.Join("test_files", "test_data", query.Name), res, t)
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}

		return mapResults
	}

	// Test namespace error
	mapResults := setupTestData()
	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}

	namespaceError := "namespace error"
	for _, q := range *namespaceQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(namespaceError)}
	}
	err := GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), namespaceError) {
		t.Errorf("GenerateReports %s was expected, got %v", namespaceError, err)
	}

	// Test storage error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	storageError := "storage error"
	for _, q := range *volQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(storageError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), storageError) {
		t.Errorf("GenerateReports %s was expected, got %v", storageError, err)
	}

	// Test pod error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	podError := "pod error"
	for _, q := range *podQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(podError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), podError) {
		t.Errorf("GenerateReports %s was expected, got %v", podError, err)
	}

	// Test VM error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	vmError := "vm error"
	for _, q := range *vmQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(vmError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), vmError) {
		t.Errorf("GenerateReports %s was expected, got %v", vmError, err)
	}

	// Test GPU capacity error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	gpuCapacityError := "gpu capacity error"
	for _, q := range append(*costNvidiaGpuMemoryCapacityMIGQueries, *costNvidiaGpuMemoryCapacityNonMIGQueries...) {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(gpuCapacityError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), gpuCapacityError) {
		t.Errorf("GenerateReports %s was expected, got %v", gpuCapacityError, err)
	}

	// Test GPU utilization error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	gpuUtilizationError := "gpu utilization error"
	for _, q := range *costNvidiaGpuUtilizationQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(gpuUtilizationError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), gpuUtilizationError) {
		t.Errorf("GenerateReports %s was expected, got %v", gpuUtilizationError, err)
	}

	// Test GPU max slices error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	gpuMaxSlicesError := "gpu max slices error"
	for _, q := range *costNvidiaGpuMaxSlicesQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(gpuMaxSlicesError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), gpuMaxSlicesError) {
		t.Errorf("GenerateReports %s was expected, got %v", gpuMaxSlicesError, err)
	}

	// Test node error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	nodeError := "node error"
	for _, q := range *nodeQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(nodeError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), nodeError) {
		t.Errorf("GenerateReports %s was expected, got %v", nodeError, err)
	}

	// Test resource optimization error
	mapResults = setupTestData()
	fakeCollector.PromConn = mockPrometheusConnection{
		mappedResults: &mapResults,
		t:             t,
	}
	resourceOptimizationError := "resourceOptimization error"
	for _, q := range *rosContainerQueries {
		mapResults[q.QueryString] = &mockPromResult{err: errors.New(resourceOptimizationError)}
	}
	err = GenerateReports(fakeCR, fakeDirCfg, fakeCollector)
	if !strings.Contains(err.Error(), resourceOptimizationError) {
		t.Errorf("GenerateReports %s was expected, got %v", resourceOptimizationError, err)
	}

	if err := fakeDirCfg.Reports.RemoveContents(); err != nil {
		t.Fatal("failed to cleanup reports directory")
	}
}

func TestGenerateReportsNoNodeData(t *testing.T) {
	mapResults := make(mappedMockPromResult)
	queryList := []*querys{nodeQueries}
	for _, q := range queryList {
		for _, query := range *q {
			res := &model.Matrix{}
			mapResults[query.QueryString] = &mockPromResult{value: *res}
		}
	}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	if err := GenerateReports(fakeCR, fakeDirCfg, fakeCollector); err != nil && err != ErrNoData {
		t.Errorf("Failed to generate reports: %v", err)
	}
	filelist, err := os.ReadDir(filepath.Join("test_files", "test_reports"))
	if err != nil {
		t.Fatalf("Failed to read expected reports dir")
	}
	if len(filelist) != 0 {
		t.Errorf("unexpected report(s) generated: %#v", filelist)
	}
}

func TestGenerateReportsWriteErrors(t *testing.T) {
	t.Run("reports path is a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "reports")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		dirs := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: path}}
		err := GenerateReports(fakeCR.DeepCopy(), dirs, newFixtureCollector(t))
		if err == nil || !strings.Contains(err.Error(), "failed to write node report") {
			t.Fatalf("expected failure on the first report, got %v", err)
		}
	})

	// A read error must stop collection at that report, even when earlier files
	// have already been written. Reading a directory stands in for an I/O error.
	for _, tc := range []struct{ prefix, report string }{
		{nodeFilePrefix, "node"},
		{podFilePrefix, "pod"},
		{volFilePrefix, "storage"},
		{vmFilePrefix, "cost vm"},
		{namespaceFilePrefix, "cost namespace"},
		{nvidiaGpuFilePrefix, "cost nvidia gpu"},
		{rosContainerFilePrefix, "resource-optimization container"},
		{rosNamespaceFilePrefix, "resource-optimization namespace"},
	} {
		t.Run(tc.report, func(t *testing.T) {
			dir := t.TempDir()
			dirs := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: dir}}
			path := filepath.Join(dir, tc.prefix+fakeTimeRange.Start.Format("200601")+".csv")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			err := GenerateReports(fakeCR.DeepCopy(), dirs, newFixtureCollector(t))
			if !errors.Is(err, syscall.EISDIR) || !strings.Contains(err.Error(), "failed to write "+tc.report+" report") {
				t.Fatalf("expected a wrapped read error for %s, got %v", tc.report, err)
			}
			if isROS := strings.HasPrefix(tc.prefix, "ros-"); errors.Is(err, ErrROSCollection) != isROS {
				t.Fatalf("only resource optimization failures should be marked as such, got %v", err)
			}
		})
	}
}

func TestGetResourceID(t *testing.T) {
	getResourceIDTests := []struct {
		name  string
		input interface{}
		want  string
	}{
		{name: "with slashes", input: "gce://openshift-gce-devel/us-west1-a/metering-ci-3-ig-m-91kw", want: "metering-ci-3-ig-m-91kw"},
		{name: "without slashes", input: "metering-ci-3-ig-m-91kw", want: "metering-ci-3-ig-m-91kw"},
		{name: "nil provider id", input: nil, want: ""},
		{name: "nonsense int", input: 35987345987, want: ""},
	}
	for _, tt := range getResourceIDTests {
		t.Run(tt.name, func(t *testing.T) {
			got := getResourceID(tt.input)
			if got != tt.want {
				t.Errorf("%s got %s want %s", tt.name, got, tt.want)
			}
		})
	}
}

func TestGenerateCostNvidiaGpuMetricsReport_NonMIGUUIDFallback(t *testing.T) {
	utilization := model.Matrix{
		{
			Metric: model.Metric{
				"Hostname":           "node-a",
				"UUID":               "GPU-uuid-a",
				"exported_namespace": "ns-a",
				"exported_pod":       "pod-a",
				"modelName":          "Tesla T4",
				"GPU_I_ID":           "",
				"GPU_I_PROFILE":      "",
				"device":             "nvidia0",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(0.5)}},
		},
	}
	uptime := model.Matrix{
		{
			Metric: model.Metric{
				"Hostname":           "node-a",
				"UUID":               "GPU-uuid-a",
				"exported_namespace": "ns-a",
				"exported_pod":       "pod-a",
				"modelName":          "Tesla T4",
				"GPU_I_ID":           "",
				"GPU_I_PROFILE":      "",
				"device":             "nvidia0",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(1.0)}},
		},
	}
	nonMIGCapacity := model.Matrix{
		{
			Metric: model.Metric{
				"pod":                           "pod-a",
				"namespace":                     "ns-a",
				"node":                          "node-a",
				"UUID":                          "GPU-uuid-a",
				"resource":                      "nvidia_com_gpu",
				"label_nvidia_com_gpu_memory":   "20480",
				"label_nvidia_com_mig_strategy": "none",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(1.0)}},
		},
	}
	maxSlices := model.Matrix{}

	mapResults := mappedMockPromResult{
		(*costNvidiaGpuUtilizationQueries)[0].QueryString:          {value: utilization},
		(*costNvidiaGpuUtilizationQueries)[1].QueryString:          {value: uptime},
		(*costNvidiaGpuMemoryCapacityMIGQueries)[0].QueryString:    {value: model.Matrix{}},
		(*costNvidiaGpuMemoryCapacityNonMIGQueries)[0].QueryString: {value: nonMIGCapacity},
		(*costNvidiaGpuMaxSlicesQueries)[0].QueryString:            {value: maxSlices},
	}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	tempReportsDir := t.TempDir()
	testDirCfg := &dirconfig.DirectoryConfig{
		Parent:  dirconfig.Directory{Path: "."},
		Reports: dirconfig.Directory{Path: tempReportsDir},
	}

	if err := generateCostNvidiaGpuMetricsReport(log, fakeCollector, testDirCfg, "202011"); err != nil {
		t.Fatalf("generateCostNvidiaGpuMetricsReport failed: %v", err)
	}

	reportPath := filepath.Join(tempReportsDir, nvidiaGpuFilePrefix+"202011.csv")
	content, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("failed to read generated nvidia report: %v", err)
	}
	row := string(content)
	if !strings.Contains(row, "pod-a") || !strings.Contains(row, ",20480,") {
		t.Fatalf("expected non-MIG capacity merge to include memory, got:\n%s", row)
	}
	if !strings.Contains(row, ",60.000000,") {
		t.Fatalf("expected gpu_pod_uptime of 60 seconds (1 sample * 60), got:\n%s", row)
	}
	if !strings.Contains(row, ",0.500000,") {
		t.Fatalf("expected gpu_pod_utilization of 0.5, got:\n%s", row)
	}
}

func TestGenerateCostNvidiaGpuMetricsReport_MIGExactKeyMerge(t *testing.T) {
	utilization := model.Matrix{
		{
			Metric: model.Metric{
				"Hostname":           "node-b",
				"UUID":               "GPU-uuid-b",
				"exported_namespace": "ns-b",
				"exported_pod":       "pod-b",
				"modelName":          "Tesla V100",
				"GPU_I_ID":           "3",
				"GPU_I_PROFILE":      "",
				"device":             "nvidia0",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(0.75)}},
		},
	}
	uptime := model.Matrix{
		{
			Metric: model.Metric{
				"Hostname":           "node-b",
				"UUID":               "GPU-uuid-b",
				"exported_namespace": "ns-b",
				"exported_pod":       "pod-b",
				"modelName":          "Tesla V100",
				"GPU_I_ID":           "3",
				"GPU_I_PROFILE":      "",
				"device":             "nvidia0",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(1.0)}},
		},
	}
	migCapacity := model.Matrix{
		{
			Metric: model.Metric{
				"exported_pod":                  "pod-b",
				"exported_namespace":            "ns-b",
				"Hostname":                      "node-b",
				"UUID":                          "GPU-uuid-b",
				"GPU_I_ID":                      "3",
				"resource":                      "nvidia_com_gpu",
				"label_nvidia_com_gpu_memory":   "10240",
				"label_nvidia_com_mig_strategy": "none",
			},
			Values: []model.SamplePair{{Timestamp: model.Time(1604691780), Value: model.SampleValue(1.0)}},
		},
	}
	maxSlices := model.Matrix{}

	mapResults := mappedMockPromResult{
		(*costNvidiaGpuUtilizationQueries)[0].QueryString:          {value: utilization},
		(*costNvidiaGpuUtilizationQueries)[1].QueryString:          {value: uptime},
		(*costNvidiaGpuMemoryCapacityMIGQueries)[0].QueryString:    {value: migCapacity},
		(*costNvidiaGpuMemoryCapacityNonMIGQueries)[0].QueryString: {value: model.Matrix{}},
		(*costNvidiaGpuMaxSlicesQueries)[0].QueryString:            {value: maxSlices},
	}

	copyfakeTimeRange := fakeTimeRange
	fakeCollector := &PrometheusCollector{
		PromConn: mockPrometheusConnection{
			mappedResults: &mapResults,
			t:             t,
		},
		TimeSeries: &copyfakeTimeRange,
	}
	tempReportsDir := t.TempDir()
	testDirCfg := &dirconfig.DirectoryConfig{
		Parent:  dirconfig.Directory{Path: "."},
		Reports: dirconfig.Directory{Path: tempReportsDir},
	}

	if err := generateCostNvidiaGpuMetricsReport(log, fakeCollector, testDirCfg, "202011"); err != nil {
		t.Fatalf("generateCostNvidiaGpuMetricsReport failed: %v", err)
	}

	reportPath := filepath.Join(tempReportsDir, nvidiaGpuFilePrefix+"202011.csv")
	content, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("failed to read generated nvidia report: %v", err)
	}
	row := string(content)
	if !strings.Contains(row, "pod-b") || !strings.Contains(row, ",10240,") {
		t.Fatalf("expected MIG exact-key merge to include memory, got:\n%s", row)
	}
	if !strings.Contains(row, ",60.000000,") {
		t.Fatalf("expected gpu_pod_uptime of 60 seconds (1 sample * 60), got:\n%s", row)
	}
	if !strings.Contains(row, ",0.750000,") {
		t.Fatalf("expected gpu_pod_utilization of 0.75, got:\n%s", row)
	}
}

func TestGetValue(t *testing.T) {
	getValueTests := []struct {
		name  string
		query saveQueryValue
		array []model.SamplePair
		want  float64
	}{
		{
			name:  "sum",
			query: saveQueryValue{Method: "sum"},
			array: []model.SamplePair{{Value: 1.3}, {Value: 2.3}, {Value: 3.3}},
			want:  6.9,
		},
		{
			name:  "sum inf",
			query: saveQueryValue{Method: "sum"},
			array: []model.SamplePair{{Value: model.SampleValue(math.Inf(1))}, {Value: 2.3}, {Value: 3.3}},
			want:  math.Inf(1),
		},
		{
			name:  "max",
			query: saveQueryValue{Method: "max"},
			array: []model.SamplePair{{Value: 1.3}, {Value: 2.3}, {Value: 3.3}},
			want:  3.3,
		},
		{
			name:  "max inf",
			query: saveQueryValue{Method: "max"},
			array: []model.SamplePair{{Value: model.SampleValue(math.Inf(1))}, {Value: 2.3}, {Value: 3.3}},
			want:  math.Inf(1),
		},
		{
			name:  "min",
			query: saveQueryValue{Method: "min"},
			array: []model.SamplePair{{Value: 1.3}, {Value: 2.3}, {Value: 3.3}},
			want:  1.3,
		},
		{
			name:  "min inf",
			query: saveQueryValue{Method: "min"},
			array: []model.SamplePair{{Value: model.SampleValue(math.Inf(1))}, {Value: 2.3}, {Value: model.SampleValue(math.Inf(-1))}},
			want:  math.Inf(-1),
		},
		{
			name:  "avg",
			query: saveQueryValue{Method: "avg"},
			array: []model.SamplePair{{Value: 1.3}, {Value: 2.3}, {Value: 3.3}},
			want:  2.3,
		},
		{
			name:  "avg inf",
			query: saveQueryValue{Method: "avg"},
			array: []model.SamplePair{{Value: model.SampleValue(math.Inf(1))}, {Value: 2.3}, {Value: 3.3}},
			want:  math.Inf(1),
		},
		{
			name:  "avg +/-inf",
			query: saveQueryValue{Method: "avg"},
			array: []model.SamplePair{{Value: model.SampleValue(math.Inf(1))}, {Value: 2.3}, {Value: model.SampleValue(math.Inf(-1))}},
			want:  math.NaN(),
		},
		{
			name:  "unknown",
			query: saveQueryValue{Method: "unknown"},
			array: []model.SamplePair{{Value: 1.3}, {Value: 2.3}, {Value: 3.3}},
			want:  0,
		},
	}
	for _, tt := range getValueTests {
		t.Run(tt.name, func(t *testing.T) {
			got := getValue(&tt.query, tt.array)
			if !nearlyEqual(got, tt.want) {
				t.Errorf("%s got %f want %f", tt.name, got, tt.want)
			}
		})
	}
}

func TestFloatToString(t *testing.T) {
	floatToStringTests := []struct {
		name  string
		input float64
		want  string
	}{
		{name: "decimal no rounding", input: 0.1234564567, want: "0.123456"},
		{name: "decimal needs rounding", input: 0.1234567890, want: "0.123457"},
		{name: "no decimal", input: 1234567890, want: "1234567890.000000"},
	}
	for _, tt := range floatToStringTests {
		t.Run(tt.name, func(t *testing.T) {
			got := floatToString(tt.input)
			if got != tt.want {
				t.Errorf("%s got %s want %s", tt.name, got, tt.want)
			}
		})
	}
}

func TestFindFields(t *testing.T) {
	findFieldsTests := []struct {
		name  string
		input model.Metric
		str   string
		want  string
	}{
		{
			name: "no matches",
			input: model.Metric{
				"endpoint": "https-main",
				"instance": "10.131.0.11:8443",
			},
			str:  "label_*",
			want: "",
		},
		{
			name: "one match",
			input: model.Metric{
				"endpoint":                              "https-main",
				"instance":                              "10.131.0.11:8443",
				"label_openshift_io_cluster_monitoring": "true",
			},
			str:  "label_*",
			want: "label_openshift_io_cluster_monitoring:true",
		},
		{
			name: "multiple matches",
			input: model.Metric{
				"endpoint":                              "https-main",
				"instance":                              "10.131.0.11:8443",
				"label_controller_tools_k8s_io":         "1.0",
				"label_openshift_io_cluster_monitoring": "true",
			},
			str:  "label_*",
			want: "label_controller_tools_k8s_io:1.0|label_openshift_io_cluster_monitoring:true",
		},
	}
	for _, tt := range findFieldsTests {
		t.Run(tt.name, func(t *testing.T) {
			got := findFields(tt.input, tt.str)
			if got != tt.want {
				t.Errorf("%s got %s want %s", tt.name, got, tt.want)
			}
		})
	}
}

func TestIterateMatrix(t *testing.T) {
	testResult := mappedResults{}
	iterateMatrixTests := []struct {
		name    string
		query   query
		matrix  model.Matrix
		results mappedResults
		want    mappedResults
	}{
		{
			name: "non-regex query",
			query: query{
				Name:        "node-allocatable-cpu-cores",
				QueryString: "kube_node_status_allocatable_cpu_cores * on(node) group_left(provider_id) max(kube_node_info) by (node, provider_id)",
				MetricKey:   staticFields{"node": "node", "provider_id": "provider_id"},
				QueryValue: &saveQueryValue{
					ValName:         "node-allocatable-cpu-cores",
					Method:          "max",
					TransformedName: "node-allocatable-cpu-core-seconds",
				},
				RowKey: []model.LabelName{"node"},
			},
			matrix: model.Matrix{
				{
					Metric: model.Metric{
						"endpoint":    "https-main",
						"instance":    "10.131.0.11:8443",
						"node":        "ip-10-0-222-213.us-east-2.compute.internal",
						"provider_id": "aws:///us-east-2c/i-070043b2c0291bdc2",
					},
					Values: []model.SamplePair{
						{Timestamp: 1604339340, Value: 4},
						{Timestamp: 1604339400, Value: 4},
						{Timestamp: 1604339460, Value: 4},
					},
				},
			},
			results: testResult,
			want: mappedResults{
				"ip-10-0-222-213.us-east-2.compute.internal": {
					"node":                              "ip-10-0-222-213.us-east-2.compute.internal",
					"provider_id":                       "aws:///us-east-2c/i-070043b2c0291bdc2",
					"node-allocatable-cpu-cores":        "4.000000",
					"node-allocatable-cpu-core-seconds": "720.000000",
				},
			},
		},
		{
			name: "with-regex query",
			query: query{
				Name:           "node-labels",
				QueryString:    "kube_node_labels",
				MetricKeyRegex: regexFields{"node_labels": "label_*"},
				RowKey:         []model.LabelName{"node"},
			},
			matrix: model.Matrix{
				{
					Metric: model.Metric{
						"endpoint":            "https-main",
						"instance":            "10.131.0.11:8443",
						"label_arch":          "amd64",
						"label_instance_type": "m5.xlarge",
						"label_os":            "linux",
						"node":                "ip-10-0-222-213.us-east-2.compute.internal",
					},
					Values: []model.SamplePair{
						{Timestamp: 1604339340, Value: 1},
						{Timestamp: 1604339400, Value: 1},
						{Timestamp: 1604339460, Value: 1},
					},
				},
			},
			results: testResult,
			want: mappedResults{
				// since reusing the testResult, this query adds node labels
				"ip-10-0-222-213.us-east-2.compute.internal": {
					"node":                              "ip-10-0-222-213.us-east-2.compute.internal",
					"provider_id":                       "aws:///us-east-2c/i-070043b2c0291bdc2",
					"node-allocatable-cpu-cores":        "4.000000",
					"node-allocatable-cpu-core-seconds": "720.000000",
					"node_labels":                       "label_arch:amd64|label_instance_type:m5.xlarge|label_os:linux",
				},
			},
		},
		{
			name: "static field with label map query",
			query: query{
				Name:        "node-capacity-cpu-cores",
				QueryString: "kube_node_status_capacity_cpu_cores * on(node) group_left(provider_id) max(kube_node_info) by (node, provider_id)",
				MetricKey:   staticFields{"node-renamed": "node", "provider-id-renamed": "provider_id"},
				QueryValue: &saveQueryValue{
					ValName:         "node-capacity-cpu-cores",
					Method:          "max",
					TransformedName: "node-capacity-cpu-core-seconds",
				},
				RowKey: []model.LabelName{"node"},
			},
			matrix: model.Matrix{
				{
					Metric: model.Metric{
						"endpoint":    "https-main",
						"instance":    "10.131.0.11:8443",
						"node":        "ip-10-0-222-213.us-east-2.compute.internal",
						"provider_id": "aws:///us-east-2c/i-070043b2c0291bdc2",
					},
					Values: []model.SamplePair{
						{Timestamp: 1604339340, Value: 4},
						{Timestamp: 1604339400, Value: 4},
						{Timestamp: 1604339460, Value: 4},
					},
				},
			},
			results: testResult,
			want: mappedResults{
				// since reusing the testResult, this query adds node labels
				"ip-10-0-222-213.us-east-2.compute.internal": {
					"node":                              "ip-10-0-222-213.us-east-2.compute.internal",
					"provider_id":                       "aws:///us-east-2c/i-070043b2c0291bdc2",
					"node-allocatable-cpu-cores":        "4.000000",
					"node-allocatable-cpu-core-seconds": "720.000000",
					"node-capacity-cpu-cores":           "4.000000",
					"node-capacity-cpu-core-seconds":    "720.000000",
					"node-renamed":                      "ip-10-0-222-213.us-east-2.compute.internal",
					"provider-id-renamed":               "aws:///us-east-2c/i-070043b2c0291bdc2",
					"node_labels":                       "label_arch:amd64|label_instance_type:m5.xlarge|label_os:linux",
				},
			},
		},
	}
	for _, tt := range iterateMatrixTests {
		t.Run(tt.name, func(t *testing.T) {
			tt.results.iterateMatrix(tt.matrix, tt.query)
			eq := reflect.DeepEqual(tt.results, tt.want)
			if !eq {
				t.Errorf("%s got:\n\t%s\n  want:\n\t%s", tt.name, tt.results, tt.want)
			}
		})
	}
}
