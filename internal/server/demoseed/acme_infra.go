package demoseed

// acmeInfra is the team's Terraform, whose resources name each other (the
// VPC's subnets, the ledger database, the API's load balancer). Five
// landed stacks, R1-R6; Theo's read replica, R7, has the demo user's
// approval and is ready to land.
var acmeInfra = repoSpec{
	Name:         "acme-infra",
	RootAt:       "2026-07-22T16:00:00Z",
	Root:         acmeInfraRoot,
	Writers:      []person{theo, jun},
	GitHubRepo:   "acme-infra",
	GitHubRepoID: 424244,
	Stacks: []stackSpec{
		{
			Branch: "base-network",
			Author: theo,
			At:     "2026-07-28T13:00:00Z",
			Landed: &landSpec{At: "2026-07-30T15:40:00Z", By: theo, ID: landID(31)},
			Reviews: []reviewSpec{
				{Title: "network: VPC, public and private subnets", Files: files("network.tf", infraNetwork), LGTMs: lgtm(jun, "2026-07-29T10:00:00Z")},
				{Title: "network: NAT gateway for the private subnets", Files: files("nat.tf", infraNAT), LGTMs: lgtm(jun, "2026-07-30T11:20:00Z")},
			},
		},
		{
			Branch: "ledger-db",
			Author: theo,
			At:     "2026-08-10T10:30:00Z",
			Landed: &landSpec{At: "2026-08-12T17:05:00Z", By: theo, ID: landID(32)},
			Reviews: []reviewSpec{
				{Title: "db: Postgres for the ledger", Files: files("db.tf", infraDB, "variables.tf", infraVariablesV2), LGTMs: lgtm(demoUser, "2026-08-11T14:00:00Z")},
			},
		},
		{
			Branch: "api-service",
			Author: theo,
			At:     "2026-08-25T09:00:00Z",
			Landed: &landSpec{At: "2026-08-28T16:30:00Z", By: theo, ID: landID(33)},
			Reviews: []reviewSpec{
				{Title: "ecs: cluster and the acme-pay service", Files: files("ecs.tf", infraECS, "variables.tf", infraVariablesV3), LGTMs: lgtm(jun, "2026-08-26T15:00:00Z")},
				{Title: "lb: public load balancer for the API", Files: files("lb.tf", infraLB), LGTMs: lgtm(jun, "2026-08-27T10:40:00Z")},
				{Title: "dns: api.acme.example", Files: files("dns.tf", infraDNS), LGTMs: lgtm(demoUser, "2026-08-28T09:10:00Z")},
			},
		},
		{
			Branch: "alarms",
			Author: jun,
			At:     "2026-09-15T14:00:00Z",
			Landed: &landSpec{At: "2026-09-16T11:00:00Z", By: jun, ID: landID(34)},
			Reviews: []reviewSpec{
				{
					Title: "alarms: page on 5xx and database CPU",
					Files: files("alarms.tf", infraAlarms),
					Threads: []threadSpec{{
						By: theo, At: "2026-09-15T16:30:00Z",
						Body:     "80% CPU for one minute will page on every deploy. Five minutes?",
						Replies:  []replySpec{{By: jun, At: "2026-09-16T09:05:00Z", Body: "Five it is."}},
						Resolved: &eventSpec{jun, "2026-09-16T09:06:00Z"},
					}},
					LGTMs: lgtm(theo, "2026-09-16T10:00:00Z"),
				},
			},
		},
		{
			Branch:      "read-replica",
			Author:      theo,
			At:          "2026-09-30T19:00:00Z",
			Description: "Move reporting queries off the primary\n\nFinance's month-end reports slow down checkout. R7 adds a read replica and points reporting at it.",
			Reviews: []reviewSpec{
				{
					Title:     "db: read replica for reporting",
					Files:     files("db.tf", infraDBReplica, "outputs.tf", infraOutputs),
					Reviewers: []person{demoUser},
					Checks:    []checkSpec{{Name: "plan", State: "success", At: "2026-09-30T19:04:00Z"}},
					LGTMs:     lgtm(demoUser, "2026-10-01T09:45:00Z"),
				},
			},
		},
	},
}

var acmeInfraRoot = map[string]string{
	"README.md": src(`# acme-infra

Terraform for Acme's AWS account. ´terraform plan´ runs on every push; a
change lands only with a green plan and one approval.

| File | What it makes |
| --- | --- |
| ´network.tf´, ´nat.tf´ | the VPC and its subnets |
| ´db.tf´ | the ledger's Postgres |
| ´ecs.tf´, ´lb.tf´, ´dns.tf´ | the acme-pay service behind api.acme.example |
| ´alarms.tf´ | what pages the on-call |
`),
	"main.tf": `terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
  backend "s3" {
    bucket = "acme-terraform-state"
    key    = "prod/terraform.tfstate"
    region = "us-east-1"
  }
}

provider "aws" {
  region = var.region
}
`,
	"variables.tf": infraVariablesV1,
	".gitstack/policy.toml": `[approvals]
min_lgtms = 1

[checks]
enabled = true
required = ["plan"]
`,
}

const infraVariablesV1 = `variable "region" {
  type    = string
  default = "us-east-1"
}
`

const infraVariablesV2 = infraVariablesV1 + `
variable "ledger_db_password" {
  type      = string
  sensitive = true
}
`

const infraVariablesV3 = infraVariablesV2 + `
variable "api_image" {
  type        = string
  description = "acme-pay container image, tagged by commit"
}
`

const infraNetwork = `resource "aws_vpc" "main" {
  cidr_block           = "10.20.0.0/16"
  enable_dns_hostnames = true
  tags                 = { Name = "acme-prod" }
}

resource "aws_subnet" "public" {
  count                   = 2
  vpc_id                  = aws_vpc.main.id
  cidr_block              = cidrsubnet(aws_vpc.main.cidr_block, 8, count.index)
  availability_zone       = ["us-east-1a", "us-east-1b"][count.index]
  map_public_ip_on_launch = true
}

resource "aws_subnet" "private" {
  count             = 2
  vpc_id            = aws_vpc.main.id
  cidr_block        = cidrsubnet(aws_vpc.main.cidr_block, 8, count.index + 10)
  availability_zone = ["us-east-1a", "us-east-1b"][count.index]
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
}
`

const infraNAT = `resource "aws_eip" "nat" {
  domain = "vpc"
}

resource "aws_nat_gateway" "main" {
  allocation_id = aws_eip.nat.id
  subnet_id     = aws_subnet.public[0].id
}

resource "aws_route_table" "private" {
  vpc_id = aws_vpc.main.id
  route {
    cidr_block     = "0.0.0.0/0"
    nat_gateway_id = aws_nat_gateway.main.id
  }
}

resource "aws_route_table_association" "private" {
  count          = 2
  subnet_id      = aws_subnet.private[count.index].id
  route_table_id = aws_route_table.private.id
}
`

const infraDB = `resource "aws_db_subnet_group" "ledger" {
  name       = "ledger"
  subnet_ids = aws_subnet.private[*].id
}

resource "aws_db_instance" "ledger" {
  identifier           = "ledger"
  engine               = "postgres"
  engine_version       = "16"
  instance_class       = "db.r6g.large"
  allocated_storage    = 200
  username             = "acme"
  password             = var.ledger_db_password
  db_subnet_group_name = aws_db_subnet_group.ledger.name
  multi_az             = true
  deletion_protection  = true
}
`

const infraDBReplica = infraDB + `
resource "aws_db_instance" "ledger_reporting" {
  identifier          = "ledger-reporting"
  replicate_source_db = aws_db_instance.ledger.identifier
  instance_class      = "db.r6g.large"
  skip_final_snapshot = true
}
`

const infraOutputs = `output "ledger_reporting_endpoint" {
  value = aws_db_instance.ledger_reporting.endpoint
}
`

const infraECS = `resource "aws_ecs_cluster" "main" {
  name = "acme-prod"
}

resource "aws_ecs_task_definition" "api" {
  family                   = "acme-pay"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = 512
  memory                   = 1024
  container_definitions = jsonencode([{
    name         = "acme-pay"
    image        = var.api_image
    portMappings = [{ containerPort = 8080 }]
    environment = [
      { name = "DATABASE_URL", value = "postgres://acme@${aws_db_instance.ledger.endpoint}/ledger" },
    ]
  }])
}

resource "aws_ecs_service" "api" {
  name            = "acme-pay"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.api.arn
  desired_count   = 3
  launch_type     = "FARGATE"
  network_configuration {
    subnets = aws_subnet.private[*].id
  }
  load_balancer {
    target_group_arn = aws_lb_target_group.api.arn
    container_name   = "acme-pay"
    container_port   = 8080
  }
}
`

const infraLB = `resource "aws_lb" "api" {
  name               = "acme-pay"
  load_balancer_type = "application"
  subnets            = aws_subnet.public[*].id
}

resource "aws_lb_target_group" "api" {
  name        = "acme-pay"
  port        = 8080
  protocol    = "HTTP"
  target_type = "ip"
  vpc_id      = aws_vpc.main.id
  health_check {
    path = "/health"
  }
}

resource "aws_lb_listener" "https" {
  load_balancer_arn = aws_lb.api.arn
  port              = 443
  protocol          = "HTTPS"
  certificate_arn   = aws_acm_certificate.api.arn
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.api.arn
  }
}
`

const infraDNS = `resource "aws_route53_zone" "acme" {
  name = "acme.example"
}

resource "aws_acm_certificate" "api" {
  domain_name       = "api.acme.example"
  validation_method = "DNS"
}

resource "aws_route53_record" "api" {
  zone_id = aws_route53_zone.acme.zone_id
  name    = "api.acme.example"
  type    = "A"
  alias {
    name                   = aws_lb.api.dns_name
    zone_id                = aws_lb.api.zone_id
    evaluate_target_health = true
  }
}
`

const infraAlarms = `resource "aws_sns_topic" "oncall" {
  name = "oncall"
}

resource "aws_cloudwatch_metric_alarm" "api_5xx" {
  alarm_name          = "acme-pay-5xx"
  namespace           = "AWS/ApplicationELB"
  metric_name         = "HTTPCode_Target_5XX_Count"
  dimensions          = { LoadBalancer = aws_lb.api.arn_suffix }
  statistic           = "Sum"
  period              = 60
  evaluation_periods  = 5
  threshold           = 10
  comparison_operator = "GreaterThanThreshold"
  alarm_actions       = [aws_sns_topic.oncall.arn]
}

resource "aws_cloudwatch_metric_alarm" "ledger_cpu" {
  alarm_name          = "ledger-cpu"
  namespace           = "AWS/RDS"
  metric_name         = "CPUUtilization"
  dimensions          = { DBInstanceIdentifier = aws_db_instance.ledger.identifier }
  statistic           = "Average"
  period              = 60
  evaluation_periods  = 5
  threshold           = 80
  comparison_operator = "GreaterThanThreshold"
  alarm_actions       = [aws_sns_topic.oncall.arn]
}
`
